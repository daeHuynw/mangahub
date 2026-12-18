# MangaHub

Manga discovery, personal reading library, live progress sync, new-chapter alerts and room chat.
Three independent Go programs: **Catalog Service** (gRPC + SQLite), **Backend** (Gin HTTP,
TCP, UDP, WebSocket + SQLite) and **TUI** (tview).

```
TUI ──HTTP/JSON, TCP, UDP, WebSocket──► Backend (Gin) ──gRPC──► Catalog Service
                                        backend.db             catalog.db
                                        (optional Redis cache between Backend and Catalog)
```

## Prerequisites

- Go 1.26 or later (no C compiler needed: SQLite driver is `modernc.org/sqlite`)
- `curl` and `jq` for the scripts
- Optional: Redis 6+ for the F07 cache
- Only to regenerate gRPC stubs: `protoc`, `protoc-gen-go`, `protoc-gen-go-grpc` (`scripts/gen-proto.sh`).
  The generated files in `gen/catalogpb` are committed.

## Run (3 terminals + TUIs)

```bash
go run ./cmd/catalog        # 1. gRPC catalog on :9092, seeds 36 manga on first start
go run ./cmd/backend        # 2. HTTP+WS :8080, TCP :9090, UDP :9091
go run ./cmd/tui            # 3. one or more TUI windows
```

Or `./scripts/demo.sh`: wipes old databases, starts catalog + backend, creates the demo
accounts and prints the demo commands. On Windows:
`powershell -ExecutionPolicy Bypass -File scripts/demo.ps1` (same steps; there is no SIGSTOP on
Windows, so the frozen-catalog case is shown with the test instead).

## Using the TUI

Log in or register on the first screen (Tab moves, Enter confirms). After login the TUI opens a
TCP session, subscribes to UDP alerts and opens the chat WebSocket; the header shows
`sync on`, `alerts on`, `chat on`.

| Key | Where | Action |
| --- | --- | --- |
| F2 | anywhere | Manga Browser (search, genre filter, details) |
| F3 | anywhere | My Library |
| F4 | anywhere | Discussion (room chat) |
| F5 | anywhere | Notifications (new-chapter alerts) |
| F6 | anywhere | Connection status / help |
| `/` | browser | focus the search box |
| `a` | browser | add the selected manga to the library |
| Enter | library | edit chapter and status |
| `+` / `-` | library | one chapter up / down |
| `r` | library | reload from the backend |
| `/join <room>` | discussion | switch room (or Enter on a room in the list) |
| Ctrl+L | anywhere | log out (closes TCP, unsubscribes UDP, closes chat) |
| Ctrl+C | anywhere | quit |

## Configuration

All settings are environment variables with defaults (see `.env.example`):

| Variable | Default | Used by |
| --- | --- | --- |
| `HTTP_ADDR` | `:8080` | backend (HTTP + `/ws`) |
| `TCP_ADDR` | `:9090` | backend (progress sync) |
| `UDP_ADDR` | `:9091` | backend (chapter alerts) |
| `CATALOG_ADDR` | `127.0.0.1:9092` | backend → catalog |
| `CATALOG_LISTEN` / `CATALOG_DB` | `:9092` / `catalog.db` | catalog |
| `CATALOG_SEED` | empty = seed built into the binary | catalog (path to another seed JSON; a read error stops the catalog) |
| `BACKEND_DB` | `backend.db` | backend |
| `JWT_SECRET` | dev value | backend (HS256, tokens valid 24 h) |
| `ADMIN_KEY` | `dev-admin-key` | backend (`X-Admin-Key` for releases) |
| `REDIS_ADDR` | empty = cache off | backend |
| `CATALOG_TIMEOUT` / `CACHE_TTL` | `2s` / `30s` | backend |
| `MANGAHUB_HTTP` / `_TCP` / `_UDP` | `http://localhost:8080`, `localhost:9090`, `localhost:9091` | TUI |
| `MANGAHUB_LOG` | `tui.log` | TUI (log file; the terminal is used by the UI) |

## Demo accounts

`alice`, `bob`, `charlie` — password `secret123` (created by `scripts/demo.sh`; databases are not committed).

## Trigger a chapter release (F04)

```bash
curl -X POST localhost:8080/api/admin/manga/one-piece/release \
  -H 'X-Admin-Key: dev-admin-key' -H 'Content-Type: application/json' \
  -d '{"total_chapters": 1131}'
```

## Tests

```bash
go test ./...
go test -race ./...
./scripts/smoke.sh          # HTTP checks against a running backend + catalog
```

Results and measured fault timings: `notes/test-log.md`. API and message formats: `notes/contracts.md`.

## Known limitations

- UDP alerts are best-effort: a lost datagram is not resent. Clients re-subscribe every 30 s;
  silent subscribers are dropped after 90 s.
- TCP sync only reaches sessions that are connected at the moment of the update; a TUI that
  reconnects reloads the library over HTTP.
- With Redis enabled, if invalidation fails (Redis down during a release) a stale detail can be
  served for at most the TTL (30 s).
- Chat history lives in the backend's memory: the last 50 messages per room (at most 200 rooms)
  are lost when the backend restarts.
- No HTTPS/TLS; intended for localhost demo.
