# MangaHub — interface contracts

> The shared rules between member A (backend) and member B (catalog + TUI).
> Changing any line needs a PR approved by the other member.
> All JSON field names are `snake_case`. Times are RFC3339 UTC, for example `2026-11-20T09:01:02Z`.

## 0. Shared decisions

| Item | Decision |
| --- | --- |
| Go module | `mangahub` (Go 1.26+) |
| SQLite driver | `modernc.org/sqlite` (pure Go, no gcc needed), driver name `"sqlite"` |
| JWT | HS256, TTL 24h, secret from env `JWT_SECRET`; claims: `uid` (int64), `username`, `exp`, `iat`, `sub` |
| Admin | Header `X-Admin-Key` must match env `ADMIN_KEY` |
| TCP session | The server issues a `session_id`; the TUI sends it as header `X-Session-ID` on every HTTP request |
| HTTP error format | Always `{"error": "<readable message>"}` |

## 1. Ports and environment variables

| Component | Env | Default |
| --- | --- | --- |
| HTTP + WebSocket (Gin) | `HTTP_ADDR` | `:8080` |
| TCP sync | `TCP_ADDR` | `:9090` |
| UDP notify | `UDP_ADDR` | `:9091` |
| Catalog gRPC (server listens on) | `CATALOG_LISTEN` | `:9092` |
| Catalog gRPC (backend dials) | `CATALOG_ADDR` | `127.0.0.1:9092` |
| Backend DB | `BACKEND_DB` | `backend.db` |
| Catalog DB | `CATALOG_DB` | `catalog.db` |
| Redis (optional) | `REDIS_ADDR` | `localhost:6379` (empty = cache off) |
| TUI → backend | `MANGAHUB_HTTP`, `MANGAHUB_TCP`, `MANGAHUB_UDP` | `http://localhost:8080`, `localhost:9090`, `localhost:9091` |

## 2. Shared data

```json
// Manga (same as message Manga in proto/catalog.proto)
{
  "id": "one-piece",
  "title": "One Piece",
  "author": "Eiichiro Oda",
  "genres": ["action", "adventure"],
  "status": "ongoing",            // "ongoing" | "completed"
  "total_chapters": 1130,
  "description": "..."
}

// LibraryItem
{
  "manga_id": "one-piece",
  "title": "One Piece",
  "status": "reading",            // "plan-to-read" | "reading" | "completed"
  "current_chapter": 25,
  "total_chapters": 1130,
  "updated_at": "2026-11-20T09:01:02Z",
  "version": 3
}
```

## 3. HTTP API (Gin, `:8080`)

Header for routes that need login: `Authorization: Bearer <JWT>`.

| # | Method + Path | Auth | Request body | Success | Errors |
| --- | --- | --- | --- | --- | --- |
| 1 | `GET /api/health` | — | — | 200 `{"status":"ok"}` | — |
| 2 | `POST /api/auth/register` | — | `{"username","password"}` (username 3–32 letters/digits; password 6–72) | 201 `{"id","username"}` | 400, 409 |
| 3 | `POST /api/auth/login` | — | `{"username","password"}` | 200 `{"token","user":{"id","username"}}` | 400, 401 |
| 4 | `GET /api/manga?q=<text>` | JWT | — | 200 `{"items":[Manga...]}` (none → `[]`) | 401, 503 |
| 5 | `GET /api/manga/:id` | JWT | — | 200 `Manga` (+ header `X-Cache: HIT/MISS` when Redis is on) | 401, 404, 503 |
| 6 | `GET /api/library` | JWT | — | 200 `{"items":[LibraryItem...]}` | 401, 503 |
| 7 | `POST /api/library` | JWT | `{"manga_id","status"?}` (default `plan-to-read`) | 201 `LibraryItem` | 400, 401, 404, 409, 503 |
| 8 | `PUT /api/library/:mangaId/progress` | JWT | `{"current_chapter": int, "status"?}` | 200 `{"manga_id","current_chapter","status","version"}` | 400, 401, 404, 503 |
| 9 | `POST /api/admin/manga/:id/release` | `X-Admin-Key` | `{"total_chapters": int}` | 200 `{"manga_id","total_chapters","notified": n}` | 400, 403, 404, 503 |
| 10 | `GET /ws` | JWT (`Authorization` header; `?token=` also accepted) | — | 101 Switching Protocols | 401 |

Rules:
- `user_id` **always** comes from the JWT, never from the body or query.
- (8) checks `0 ≤ current_chapter ≤ total_chapters` (from gRPC `GetManga`). The TCP push happens only **after** the DB write succeeds.
- (9) broadcasts over UDP only when `UpdateChapters` succeeds.

## 4. TCP sync (`:9090`) — every message is one JSON line ending in `\n`

| Direction | Message | Notes |
| --- | --- | --- |
| C → S | `{"type":"auth","token":"<JWT>"}` | Must be the first line, within 5 seconds |
| S → C | `{"type":"auth_ok","session_id":"s7"}` | |
| S → C | `{"type":"auth_error","error":"invalid token"}` | The server closes the connection right after |
| S → C | `{"type":"progress_updated","manga_id":"one-piece","current_chapter":25,"status":"reading","version":3}` | Sent only to the **other sessions** of the **same user** |
| C → S | `{"type":"ping"}` | Optional, every 30 s |
| S → C | `{"type":"pong"}` | |

The TUI ignores `progress_updated` when `version` ≤ the version it already shows.

## 5. UDP notify (`:9091`) — every datagram is one JSON object, < 1200 bytes

| Direction | Message | Notes |
| --- | --- | --- |
| C → S | `{"type":"subscribe","token":"<JWT>"}` | Resent every 30 s (heartbeat); the server drops entries silent for > 90 s |
| S → C | `{"type":"subscribed"}` | Ack, may be lost → the client retries up to 3 times, 1 s apart |
| C → S | `{"type":"unsubscribe","token":"<JWT>"}` | On logout / quit |
| S → C | `{"type":"new_chapter","manga_id":"one-piece","title":"One Piece","total_chapters":1131}` | Best-effort, may be lost |
| S → C | `{"type":"error","error":"invalid token"}` | |

## 6. WebSocket chat (`GET /ws`)

| Direction | Message | Notes |
| --- | --- | --- |
| C → S | `{"type":"join","room":"one-piece"}` | Switch room (leaves the old one). Default on connect: `general` |
| C → S | `{"type":"chat","room":"general","text":"..."}` | `text` 1–500 characters; the server ignores any `from` sent by the client |
| S → C | `{"type":"chat","room":"general","from":"alice","text":"...","at":"<RFC3339>"}` | |
| S → C | `{"type":"history","room":"general","messages":[<chat>, ...]}` | On connect and on every join, before `joined`: the room's last 50 chat messages, oldest first. Not sent for a room with none. Kept in memory only (lost on restart, at most 200 rooms) |
| S → C | `{"type":"system","room":"general","text":"bob joined"}` | joined / left |
| S → C | `{"type":"error","text":"you are not in room general"}` | Sent to a room that is not the current one |

Rooms offered by the TUI: `general`, plus one room per manga id (e.g. `one-piece`).

## 7. gRPC (Catalog, `:9092`) — see `proto/catalog.proto`

| RPC | Errors returned | Backend maps to HTTP |
| --- | --- | --- |
| `SearchManga(query, limit)` | `Internal` | 500 |
| `GetManga(id)` | `InvalidArgument` (empty id), `NotFound` | 400, 404 |
| `UpdateChapters(id, total_chapters)` | `NotFound`, `InvalidArgument` (lower than the current count) | 404, 400 |
| (every RPC) | `Unavailable` (catalog stopped), `DeadlineExceeded` (over 2 s) | 503 |

The backend always calls with `context.WithTimeout(..., 2*time.Second)`.

## 8. Demo accounts

`alice`, `bob`, `charlie`, password `secret123` (created by `scripts/demo.sh`; the DB is not committed).
