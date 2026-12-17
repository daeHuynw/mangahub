# MangaHub — Technical Report

**Group:** [XX] | **Repository:** [GitHub link]

**Members:** Nguyễn Đăng Hoan ([student ID], member A) and Nguyen Thai Bao ([student ID], member B)

All measured values come from the runs recorded in `notes/test-log.md`: A's first runs on Linux with
a stub catalog, then B's re-runs with the real catalog on Windows 11 (same results).

## 1. System Architecture

```
   TUI #1, #2, ... (cmd/tui, tview)
        |HTTP     |TCP      |UDP      |WebSocket
        |JSON     |lines    |dgrams   |JSON frames
        v         v         v         v
   +------------------------------------------+
   | Backend (cmd/backend, Gin)               |----> backend.db: users, user_library
   |  :8080 REST + GET /ws   :9090 TCP sync   |
   |  :9091 UDP alerts                        |
   +-------------------+----------------------+
                       | gRPC, 2 s deadline per call   (optional Redis in front of GetManga)
                       v
   +------------------------------------------+
   | Catalog Service (cmd/catalog, grpc-go)   |----> catalog.db: manga, manga_genres
   |  :9092 SearchManga/GetManga/UpdateChapters|
   +------------------------------------------+
```

Three programs run separately: `cmd/catalog`, `cmd/backend` and any number of `cmd/tui`. Ports
come from environment variables with the defaults shown. Each SQLite file has one owner: the
backend never opens `catalog.db` and asks for `total_chapters` over gRPC; the TUI has no database
and never talks to the catalog. The user id always comes from the verified JWT.

After login the TUI opens a TCP session (JWT as first line, gets a `session_id` that it sends back
as `X-Session-ID` on HTTP calls), subscribes to UDP alerts, and opens the WebSocket with the JWT in
the `Authorization` header. Ctrl+L closes all three. Each network client runs in its own goroutine
and only `app.QueueUpdateDraw` touches widgets; the UI tests run under `-race` on a tcell
simulation screen to check this.

## 2. Why These Technologies?

### HTTP REST (Gin) — accounts, search, library, progress

- **Feature.** Register/login (F01), search and details (F02), library and progress (F03), admin release (F04).
- **Data flow.** TUI → `POST /api/auth/login` → bcrypt check in `backend.db` → HS256 JWT (24 h, claims `uid`, `username`).
  Every protected route passes `RequireAuth`, which verifies the token and puts `uid` in the Gin context.
  Handlers only ever use that `uid`; a `user_id` in the body is ignored, so user B cannot read or change user A's rows.
- **Why HTTP.** These are request/response actions that need a clear answer per action, and status codes
  express outcomes directly: 400 invalid input, 401 no/invalid token, 403 wrong admin key, 404 unknown manga
  or not in library, 409 duplicate username or library entry, 503 catalog unavailable. Every error body is
  `{"error": "..."}` so the TUI can show the server's message.
- **What can fail.** A frozen dependency could make a handler hang; every gRPC call therefore has a 2 s deadline
  and becomes 503. Concurrent writes to SQLite could fail with `SQLITE_BUSY`; the store uses one connection,
  `busy_timeout(5000)` and WAL, and the progress update is a single `UPDATE … version = version + 1 RETURNING`
  inside a transaction (20 concurrent PUTs → version exactly 21, tested). Limitation: no HTTPS, tokens cannot
  be revoked before expiry.

### TCP — reading-progress sync between sessions of the same user

- **Feature.** F03: two TUIs logged in as alice; a chapter change in TUI A appears in TUI B without refresh.
- **Data flow.** TUI connects to :9090 and sends `{"type":"auth","token":…}\n` as its first line within 5 s.
  The server verifies the JWT with the same `auth.Verify` as HTTP, gives a `session_id`, and stores the session in
  `Hub.users[uid][session_id]`. TUI A sends `PUT /api/library/:id/progress` with header `X-Session-ID`. The handler
  validates `0 ≤ chapter ≤ total_chapters` (total from gRPC), commits to SQLite, and **only after the commit** calls
  `Hub.SendToUser(uid, progress_updated, except=X-Session-ID)`. Each session has its own buffered channel and writer
  goroutine, so one slow client cannot block the others or the HTTP handler.
- **Why TCP.** It is a long-lived, ordered, connection-oriented channel: the server can push at any time and
  the connection itself tells the server when a session is gone (EOF → removed from the hub). Polling HTTP would
  add delay and load.
- **Why framing.** TCP is a byte stream, not a message queue: one `Write` can arrive split or merged with another.
  Every message is one JSON object ending in `\n` and the reader uses `bufio.Scanner` per line. A client that
  forgets the `\n` never completes its auth line and is closed after 5 s (tested).
- **What can fail.** Disconnect → read loop ends → session removed, channel closed. A full send buffer → event
  dropped for that session (logged) instead of blocking. Events missed while disconnected are not replayed;
  `version` lets the TUI ignore stale events, and a reconnecting TUI reloads over HTTP.

### UDP — best-effort new-chapter alerts

- **Feature.** F04: subscribed TUIs show an in-app notification when an admin releases a chapter.
- **Data flow.** TUI sends `{"type":"subscribe","token":…}` from its own UDP socket; the server verifies the
  JWT and stores the datagram's **source address** with `lastSeen`; it answers `subscribed`. The TUI repeats
  subscribe every 30 s (heartbeat); entries silent for 90 s expire. `POST /api/admin/manga/:id/release`
  (`X-Admin-Key`) calls gRPC `UpdateChapters`; **only if it succeeds** the backend sends one
  `{"type":"new_chapter",…}` datagram to each subscriber and returns `notified: n`.
- **Why UDP.** An alert is small, independent and time-sensitive; losing one is acceptable (the library still shows
  the real count over HTTP). There is no connection to keep per client and one datagram = one message, so no framing.
- **What can fail.** Datagrams can be lost, duplicated or reordered — we do not claim delivery; `notified` counts
  datagrams handed to the OS, not received ones. An unsubscribed client never gets alerts because the server only
  knows addresses that subscribed. A closed client port makes Linux report "connection refused" on the next
  read; the server logs it and continues (tested: dead receiver does not stop the server). NAT/firewalls can block
  replies; out of scope for localhost.

### WebSocket — live chat

- **Feature.** F05, Discussion screen (F4): `general` plus one room per manga; messages arrive while
  the user types.
- **Data flow.** `GET /ws` checks the JWT before the upgrade (bad token → 401, no socket). One hub
  goroutine owns all rooms and each client's current room, so there is no shared map or mutex. Each
  connection has a read goroutine and exactly one write goroutine (gorilla allows one writer) fed by
  a 32-message channel. For `chat` the hub takes `from` from the token, checks 1-500 characters and
  the room, and sends to that room only.
- **Why WebSocket.** Chat is many-to-many and pushed by the server, unlike TCP sync (one user's own
  sessions). It starts as HTTP on the same port, so it reuses Gin and the JWT check, and frames carry
  whole messages, so no newline framing.
- **What can fail.** A killed TUI (`close 1006`) is removed and the room sees "left" (tested live).
  A frozen peer is dropped after 60 s without a pong (ping every 50 s). A slow reader fills its
  buffer and is dropped instead of blocking the room. The TUI reconnects and rejoins its room, but
  there is no history. The JWT used to go in `?token=`, which Gin's request log printed in full; the
  TUI now uses the header.

### gRPC — Gin ↔ Catalog Service

- **Feature.** F02 search/details, F03 (`total_chapters` for validation) and F04 (`UpdateChapters`)
  use three unary RPCs from `proto/catalog.proto`; stubs are generated and committed.
- **Data flow.** The catalog runs as its own process with `catalog.db` (36 manga, seeded only when
  empty). Every call from the backend has a 2 s deadline, which travels with the request, so the
  server stops work too (tested). `UpdateChapters` is one conditional `UPDATE ... WHERE
  total_chapters < ?`, so concurrent releases never lower the count (20 at once tested).

  | Situation | gRPC status | HTTP |
  | --- | --- | --- |
  | empty id, new total ≤ current | `InvalidArgument` | 400 |
  | unknown id | `NotFound` | 404 |
  | DB error, panic | `Internal` (no details sent) | 500 |
  | catalog stopped / frozen | `Unavailable` / `DeadlineExceeded` | 503 |

- **Why gRPC.** The `.proto` file is the typed contract between two members' processes (a contract
  test runs A's client against B's server); status codes and deadlines are built in, which is what
  the "catalog down" case needs.
- **What can fail.** Stopped catalog → 503 at once (12 ms Linux, 2 ms Windows). Frozen catalog →
  503 after the deadline (2012 ms, Linux only, no SIGSTOP on Windows). Restarted catalog → works
  again without restarting the backend (3 ms). D1: on Windows the first call after start can time
  out because grpc-go's `dns` resolver waits for a TXT lookup; `127.0.0.1` instead of `localhost`
  avoids it (3 ms). Plaintext, no retries.

### Redis (optional F07) — cache-aside for `GET /api/manga/:id`

- **Feature / flow.** `cache.CachedCatalog` wraps the gRPC client. Read: `GET manga:<id>` → HIT returns it
  (`X-Cache: HIT`); MISS calls gRPC `GetManga` and `SET` with TTL 30 s (`X-Cache: MISS`). Release: gRPC
  `UpdateChapters` first, then `DEL manga:<id>`, so the next read is a MISS with the new count. The catalog SQLite
  stays the source of truth; errors (404/503) are never cached.
- **What can fail.** Redis down → each Redis call is bounded by 200 ms, the request falls back to gRPC and still
  returns 200 (tested). If the `DEL` fails, a stale value can live up to the 30 s TTL.

## 3. Implementation & Verification

### Flow 1 — progress sync (F03, HTTP + TCP)

```
TUI A            Gin backend                    SQLite        Catalog (gRPC)     TUI B
  | PUT /api/library/naruto/progress {12}          |                 |               |
  | X-Session-ID: s2, Bearer JWT                  |                 |               |
  |------------->| RequireAuth → uid=1            |                 |               |
  |              |-- GetManga(naruto), 2s deadline ---------------->|               |
  |              |<------------------------- total_chapters=700 ----|               |
  |              | 0 ≤ 12 ≤ 700 ✓                 |                 |               |
  |              |-- UPDATE … version+1 --------->|                 |               |
  |              |<-- version=2, COMMIT ----------|                 |               |
  |              |-- Hub.SendToUser(1, ev, except s2) ------------------------------->|
  |              |      {"type":"progress_updated",…,"version":2}\n                  |
  |<-- 200 {version:2}                            |                 |   B redraws   |
```

### Flow 2 — chapter release (F04, HTTP → gRPC → UDP)

```
Admin (curl)     Gin backend                 Catalog (gRPC)        Subscribed TUIs
  | POST /api/admin/manga/naruto/release {701}, X-Admin-Key     |
  |------------->| RequireAdmin ✓                                |
  |              |-- UpdateChapters(naruto,701), 2s ------->|    |
  |              |<------------------- Manga{total=701} ----|    |
  |              | (Redis: DEL manga:naruto)                     |
  |              |-- UDP {"type":"new_chapter",…} -------------->| alice, bob
  |<-- 200 {"notified":2}                                        |
```

### Test table (from `notes/test-log.md`)

| Feature / protocol | Condition | Expected | Observed |
| --- | --- | --- | --- |
| HTTP auth | wrong password / duplicate username | 401 / 409 | 401 / 409 |
| HTTP auth | protected route without or with forged token | 401 | 401 |
| HTTP persistence | stop + start backend, log in again | data kept | login OK, library row (chapter 12, v2) kept |
| HTTP validation | progress 99999 (> total), −1, `"ten"` | 400, no TCP push | 400, push count 0 |
| HTTP isolation | bob PUTs alice's manga | 404 | 404 |
| HTTP concurrency | 20 parallel PUTs, `-race` | version 21 | version 21, no race |
| TCP sync | alice s2 updates, s3 + bob connected | only s3 receives | only s3 received v2 event |
| TCP auth | forged token / no `\n` | `auth_error` / closed after 5 s | as expected |
| UDP | 2 subscribed, 1 not | 2 receive | 2 received, `notified: 2`; unsubscribed got nothing |
| UDP | subscriber's port closed | server keeps running | next subscriber still served |
| gRPC fault | `kill -STOP` catalog | 503 ≤ 2 s | 503 in 2012 ms |
| gRPC fault | `kill` catalog | 503 fast | 503 in 12 ms |
| gRPC recovery | restart catalog | 200, no backend restart | 200 in 11 ms |
| Redis | MISS → HIT → release → MISS | new count after release | as expected (miniredis test) |
| Redis down | Redis stopped | still 200 | 200 from gRPC |
| gRPC (real catalog) | stop / restart catalog on Windows, backend untouched | 503 fast, then 200 | 503 in 2 ms; 200 in 3 ms |
| TCP via TUI | A presses `+`; B same user, C other user | only B redraws | B in 41 ms, `pushed to 1 session(s)` |
| UDP via TUI | release; A, B subscribed, C logged out | A, B show alert | `sent to 2/2`, C nothing |
| WebSocket | forged token / room isolation / killed client | 401 / no cross-room / removed | as expected, chat keeps working |

## 4. Challenges, Reflection & Contributions

**Real defect: D5, an auth line without `\n` was accepted (TCP framing).**
*Symptom.* `TestMissingNewlineTimesOut` failed once in a full parallel `go test -race ./...` run and
passed 5/5 alone. Even in passing runs the server log showed a session created exactly at the 5 s
auth timeout (`user 1 +s1`) for a client that never sent `\n`.
*Cause.* When the read deadline expires, `bufio.ScanLines` returns the bytes still in the buffer as a
final token even without a newline, so `sc.Scan()` returned the unterminated auth line and the server
authenticated it. Whether `auth_ok` reached the client before the socket closed was a race, hence the
flaky test. The framing rule "one JSON object per line" was not enforced for the first message.
*Fix (A, PR #5).* `handle` uses its own split function `scanLines`, which returns a token only for a
line ending in `\n`, never for leftover bytes at EOF or after a read error.
*Retest.* `TestScanLinesRequiresNewline` covers the deadline-error and EOF cases, a full line, CRLF
and an unterminated last line: it fails with `bufio.ScanLines` and passes with `scanLines`. The full
`go test -race ./...` passes and the server log shows `sent no auth line: i/o timeout` with no
session. Other defects with the same symptom → cause → fix → retest record are in
`notes/defects.md`: D1 (first gRPC call waited 2 s for a DNS TXT lookup on Windows), D3 (logout left
the UDP subscription alive for 90 s), D2 and D4 (TUI).

**Known limitations.** No chat history, so a client that reconnects sees only new messages. UDP
alerts are not resent; `notified` counts datagrams handed to the OS. TCP events missed while a
session is disconnected are not replayed (the TUI reloads over HTTP). If the Redis `DEL` fails, a
stale detail can be served for up to the 30 s TTL. JWTs cannot be revoked before they expire. No
TLS anywhere. TUI flows were tested on a tcell simulation screen against the live backend; on the
real console only start-up, login and Ctrl+C (checklist in `notes/test-log.md`).

**Contributions.**

- *A (Nguyễn Đăng Hoan):* configuration, `backend.db` schema and store, bcrypt + JWT auth and the
  `RequireAuth`/`RequireAdmin` middleware, all REST handlers, the gRPC catalog client, the TCP sync hub,
  the UDP notifier, the admin release path, the Redis cache, the gRPC fault-timing and concurrency
  tests, `scripts/`, README, report sections 2 (HTTP, TCP, UDP, Redis) and 3, and the fixes for D1, D5
  and a `-race` failure in `App.Stop`.
- *B (Nguyen Thai Bao):* Catalog Service (repository, seed, gRPC server), the whole TUI with its four
  network clients, the WebSocket hub, their tests and the live end-to-end test, report sections 1,
  WebSocket and gRPC; found D1 and D5 while testing.
- *Together:* the interface contracts in `notes/contracts.md`.

**AI-assisted work.** Every use of AI in the project:

| AI tool | Part / files | What the AI did | What we checked or changed | Member |
| --- | --- | --- | --- | --- |
| Claude Code | Catalog Service: `internal/catalog`, `cmd/catalog` | wrote the repository, seed loader and gRPC server | contract test with A's client; 20 concurrent `UpdateChapters` never lower the count | B |
| Claude Code | TUI: `internal/tui/**` | wrote the screens, the TCP/UDP/WebSocket clients and UI tests | `-race` runs; fixed hung tests, D3, D4 and a widget touched outside the event loop | B |
| Claude Code | WebSocket hub: `internal/chat` | wrote the hub and the read/write goroutines | fixed a `defer` order deadlock in the client; killed-client test live | B |
| Claude Code | fixes in `internal/tcpsync` (D5), `internal/api/catalog_client.go` (D1), `internal/tui` (`App.Stop`) | wrote the fixes and regression tests | each new test fails on the old code and passes on the new; full `go test -race ./...` | A |
| Claude Code | `REPORT.md`, `README.md`, `notes/` | drafted and shortened text | every number checked against `notes/test-log.md`; claims checked against the code | A, B |

Three meaningful interactions (full list in `notes/ai-log.md`):
1. *Corrected (B).* AI-written UI tests called `t.Fatalf` inside the tview event loop; when an
   assertion failed the event loop died and the test hung until the 10 min timeout. Found with a
   goroutine dump (`-timeout 60s`); fixed by asserting outside the loop and giving the helper a 5 s
   timeout.
2. *Verification decision (B).* For D1 the AI first blamed a Windows firewall prompt. We did not
   accept that without evidence: reproduced it three times, read the grpc-go resolver logs, timed the
   DNS TXT query (~2.9 s) and measured both candidate fixes (3 ms and 10 ms) before A changed the code.
3. *Verified before merging (A).* For D5 the AI proposed a custom split function. We accepted it only
   after the new `TestScanLinesRequiresNewline` failed with `bufio.ScanLines` and passed with
   `scanLines`, and the server log no longer showed a session for a client without `\n`.
