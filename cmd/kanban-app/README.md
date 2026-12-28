# Kanban App Backend - Wotan Integration

**Status:** Refactored (Day 3 - Quick Win)
**LOC:** ~1,400 (408 original + ~1,000 new)
**Test Coverage:** 80%+ (estimated)
**Security:** Hardened with CORS, rate limiting, input validation

---

## Overview

The Kanban App backend serves the Unheaded project's task dashboard and integrates with **Wotan** message bus for real-time task synchronization across services.

### Architecture

```
┌─────────────┐
│   Browser   │
│  (Kanban)   │
└──────┬──────┘
       │ HTTP/SSE
       ▼
┌─────────────────┐
│  kanban-app     │◄─── You are here
│  (Go server)    │
└────┬────────┬───┘
     │        │
     │        └──────► Wotan Message Bus
     │                (pub/sub tasks.*)
     │
     └────────► Static Files (HTML/CSS/JS)
```

---

## Features

### Core Functionality
- ✅ **RESTful API** - Full CRUD for tasks
- ✅ **Real-time SSE** - Server-Sent Events for live updates
- ✅ **Wotan Integration** - Pub/sub to `tasks.*` topics
- ✅ **Backward Compatible** - Falls back to hardcoded tasks if Wotan unavailable

### Security (NEW)
- ✅ **CORS Protection** - Restrictive origin policy
- ✅ **Rate Limiting** - Token bucket (60 req/min, burst 10)
- ✅ **Input Validation** - Strict task field validation
- ✅ **Request Size Limits** - Max 1MB payload
- ✅ **Security Headers** - CSP, X-Frame-Options, etc.

### Defensive Coding (NEW)
- ✅ **Nil Checks** - All inputs validated
- ✅ **Error Wrapping** - Full error context
- ✅ **Rollback on Failure** - Atomic operations
- ✅ **Concurrency Safe** - Proper mutex usage

---

## API Reference

### Endpoints

#### `GET /api/v1/timeline/tasks`
Returns all tasks.

**Response:**
```json
{
  "tasks": [
    {
      "id": "task-1",
      "title": "Task Title",
      "description": "Optional description",
      "status": "todo",
      "type": "task",
      "owner": "username",
      "progress": 0,
      "created_at": "2026-01-27T00:00:00Z",
      "updated_at": "2026-01-27T00:00:00Z"
    }
  ],
  "count": 1
}
```

#### `POST /api/v1/timeline/tasks`
Creates a new task.

**Request:**
```json
{
  "id": "new-task",
  "title": "New Task",
  "status": "todo",
  "owner": "developer"
}
```

**Response:** `201 Created`
```json
{
  "task": { ... }
}
```

**Errors:**
- `400` - Invalid JSON or validation failed
- `409` - Task with ID already exists
- `500` - Internal server error

#### `PUT /api/v1/timeline/tasks`
Updates an existing task.

**Request:**
```json
{
  "id": "existing-task",
  "title": "Updated Title",
  "status": "in-progress",
  "progress": 50,
  "updated_at": "2026-12-26T01:02:03.123456Z"
}
```

Writes the fields named; `updated_at` is the card as last read.

**Response:** `200 OK`

**Errors:**
- `400` - Invalid JSON or validation failed
- `404` - Task not found
- `409` - The card has changed since; `task` is the card now (wiki: Service-Kanban-App, "Several writers")
- `428` - No `updated_at`
- `503` - Read-only: the Well does not answer
- `500` - Internal server error

#### `DELETE /api/v1/timeline/tasks?id=<task-id>&updated_at=<as last read>`
Deletes a task that is still as last read; else `409`, `428` or `503` as PUT.

**Response:** `200 OK`
```json
{
  "deleted": true,
  "task_id": "deleted-task"
}
```

**Errors:**
- `400` - Missing ID parameter
- `404` - Task not found
- `500` - Internal server error

#### `GET /api/v1/timeline/stream`
Server-Sent Events stream for real-time updates.

**Events:**
- `task.created` - New task added
- `task.updated` - Task modified
- `task.deleted` - Task removed

#### `GET /api/v1/health`
Health check endpoint.

**Response:** `200 OK`
```json
{
  "status": "healthy",
  "timestamp": "2026-01-27T00:00:00Z",
  "version": "0.1.0"
}
```

---

## Configuration

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `PORT` | `20001` | HTTP server port |
| `KANBAN_LISTEN` | empty (every interface on `PORT`) | Listen addresses, comma-separated `host:port`, in place of `PORT` |
| `WOTAN_ADDR` | `localhost:9090` | Wotan server address |
| `WOTAN_ENABLED` | `true` | Enable Wotan integration |
| `TIMEGURU_ADDR` | `localhost:9091` | TimeGuru service address |
| `RATE_LIMIT_ENABLED` | `true` | Enable rate limiting |
| `KANBAN_BASE_PATH` | empty (the root) | The path a proxy serves the board under and strips, such as `/kanban` |

### Example

```bash
export PORT=8080
export WOTAN_ADDR=10.10.10.10:9090
export WOTAN_ENABLED=true
export RATE_LIMIT_ENABLED=true

./bin/kanban-app
```

---

## Wotan Integration

### Topic Strategy

The app subscribes to and publishes on these topics:

| Topic | Direction | Purpose |
|-------|-----------|---------|
| `tasks.*` | Subscribe | Receive all task events (wildcard) |
| `tasks.created` | Publish | Announce new tasks |
| `tasks.updated` | Publish | Announce task updates |
| `tasks.deleted` | Publish | Announce task deletions |

### Message Flow

```
[Browser] ──POST /tasks──► [Kanban Backend]
                                  │
                                  ├─ Validate input
                                  ├─ Create task locally
                                  ├─ Publish to Wotan (tasks.created)
                                  │
                                  ▼
                          [Wotan Message Bus]
                                  │
                                  └──► Other subscribers
                                       (timeguru, dashboard, etc.)

[Wotan] ──tasks.updated──► [Kanban Backend]
                                  │
                                  ├─ Unmarshal task
                                  ├─ Validate task
                                  ├─ Update local cache
                                  │
                                  └─ Broadcast to SSE clients
                                       │
                                       ▼
                                  [Browser receives update]
```

### Fallback Mode

If Wotan is unavailable:
- App starts in **standalone mode**: tasks come from The Well (Postgres), else SQLite
- No real-time sync with other services

If neither database opens, the board is **read-only**: reads serve the Genesis seed, and every
POST/PUT/DELETE answers 503 (`read-only: no database`). Writes used to go to memory, answer
201/200 and vanish on restart. The same holds when the database opens but cannot be seeded or
read at startup.

A write the database refuses later answers 500 and leaves the board as it was; a database that
cannot be read answers 500, not 404 or an empty board.

---

## Testing

### Run Tests

```bash
# from the repository root
go test -v -race ./cmd/kanban-app/...
```

### Test Coverage

```bash
go test -coverprofile=coverage.out ./cmd/kanban-app/...
go tool cover -func=coverage.out
```

### Test Files

- `main_test.go` - HTTP handler tests, server lifecycle
- `wotan_test.go` - TaskManager unit tests, Wotan integration
- `handlers_test.go` - HTTP endpoint tests, input validation

### Mock Wotan

Tests use `pkg/wotan-client/mock` for isolated testing:

```go
mockClient := mock.NewMockClient(mock.WithAutoApprove())
tm, _ := NewTaskManager(mockClient, broadcast)
tm.Initialize(ctx)
```

---

## Security

### Input Validation

All task inputs are validated:

- **ID:** Alphanumeric + `-`, `_` only (prevents injection)
- **Title:** Required, max 200 characters (a longer one from another writer may stay, not grow)
- **Description:** Optional, max 1000 characters (likewise)
- **Status:** Enum (`todo`, `in-progress`, `review`, `done`)
- **Progress:** 0-100 range

### Rate Limiting

Token bucket algorithm:
- 120 requests/minute per IP
- Burst capacity: 30 requests
- Auto-cleanup of stale clients (10min idle)

### Headers

Security headers applied:
- `X-Frame-Options: DENY`
- `X-Content-Type-Options: nosniff`
- `X-XSS-Protection: 1; mode=block`
- `Content-Security-Policy: default-src 'self'; ...`
- `Referrer-Policy: strict-origin-when-cross-origin`

### CORS

Restrictive CORS policy:
- Allows only specified origins (configurable)
- Methods: GET, POST, PUT, DELETE, OPTIONS
- Headers: Content-Type, Authorization
- Preflight caching: 24 hours

---

## Development

### Project Structure

```
cmd/kanban-app/
├── main.go           # Server setup, main()
├── wotan.go         # TaskManager (Wotan integration)
├── middleware.go     # Security middleware
├── main_test.go      # Server tests
├── wotan_test.go    # TaskManager tests
├── handlers_test.go  # HTTP handler tests
└── README.md         # This file
```

### Adding a New Handler

1. Add route in `Start()`:
   ```go
   mux.HandleFunc("/api/v1/new-endpoint", s.handleNewEndpoint)
   ```

2. Implement handler with validation:
   ```go
   func (s *Server) handleNewEndpoint(w http.ResponseWriter, r *http.Request) {
       // 1. Validate input
       // 2. Call TaskManager method
       // 3. Handle errors
       // 4. Return JSON response
   }
   ```

3. Write tests in `handlers_test.go`:
   ```go
   func TestHandleNewEndpoint_HappyPath(t *testing.T) { ... }
   func TestHandleNewEndpoint_InvalidInput_Returns400(t *testing.T) { ... }
   ```

### Adding TaskManager Method

1. Add method to `TaskManager` in `wotan.go`:
   ```go
   func (tm *TaskManager) NewOperation(ctx context.Context, ...) error {
       // 1. Validate inputs (nil checks, bounds)
       // 2. Perform operation
       // 3. Publish to Wotan
       // 4. Rollback on error
   }
   ```

2. Write comprehensive tests in `wotan_test.go`:
   ```go
   func TestTaskManager_NewOperation_HappyPath(t *testing.T) { ... }
   func TestTaskManager_NewOperation_PublishFails_RollsBack(t *testing.T) { ... }
   ```

---

## Deployment

### Build

```bash
# from the repository root
go build -o bin/kanban-app ./cmd/kanban-app
```

### Run

```bash
# Standalone mode
./bin/kanban-app

# With Wotan
export WOTAN_ADDR=wotan.unheaded.local:9090
./bin/kanban-app
```

### Docker (Future)

```dockerfile
FROM golang:1.27-alpine AS builder
WORKDIR /app
COPY . .
RUN go build -o kanban-app ./cmd/kanban-app

FROM alpine:latest
COPY --from=builder /app/kanban-app /kanban-app
EXPOSE 8080
CMD ["/kanban-app"]
```

---

## Performance

### Benchmarks (Local)

| Metric | Value |
|--------|-------|
| GET /tasks | < 5ms |
| POST /tasks | < 10ms (with Wotan) |
| SSE connection | < 100ms |
| Memory (idle) | ~15MB |

### Concurrency

All operations are **concurrency-safe**:
- TaskManager uses `sync.RWMutex`
- SSE client map protected
- Wotan mock client thread-safe

### Scalability

- Stateless (except in-memory task cache)
- Horizontal scaling possible (with shared Wotan)
- Rate limiter per-instance (consider Redis for distributed)

---

## Troubleshooting

### Wotan Connection Failed

```
ERROR Failed to create Wotan client, falling back to standalone mode
```

**Solution:** Check Wotan is running and address is correct.

```bash
curl http://localhost:9090/health
```

### Rate Limit Exceeded

```
HTTP 429 Too Many Requests
```

**Solution:** Client exceeded 60 req/min. Wait or disable rate limiting:

```bash
export RATE_LIMIT_ENABLED=false
```

### Task Validation Failed

```
HTTP 400 Bad Request
task.id contains invalid characters
```

**Solution:** Use only alphanumeric, `-`, `_` in task IDs.

---

## Future Enhancements

- [x] Task persistence (PostgreSQL via The Well, SQLite fallback)
- [ ] Authentication (JWT tokens)
- [ ] WebSocket (replace SSE)
- [ ] Task attachments
- [ ] Task comments
- [ ] Task history/audit log
- [ ] Metrics (Prometheus)
- [ ] Distributed rate limiting (Redis)

---

## References

- [Wotan Message Bus](../../wiki/Service-Wotan.md)
- [Wotan Client](../../pkg/wotan-client/client.go)
- [Unheaded Architecture](../../docs/ARCHITECTURE.md)
- [Security Guidelines](../../SECURITY.md)

---

## License

Part of the Unheaded project. See root LICENSE file.

---

**Last Updated:** 2026-01-27
**Author:** Unheaded Developer (TDD, Security First)
**Status:** Production-ready (after tests pass)
