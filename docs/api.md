# API

The HTTP surface of the `api` binary: a `tasks` resource under `/api/v1` and two health
probes. Requests and responses are JSON, and there is no authentication. Locally the API
is on <http://localhost:8080> (`HTTP_PORT`). How a request travels through the code is in
[application.md](application.md#the-api).

## Endpoints

| Method | Path | Success | Notes |
| --- | --- | --- | --- |
| GET | `/healthz` | 200 `{"status":"ok","version":"..."}` | Liveness. Never touches the database |
| GET | `/readyz` | 200 `{"status":"ready"}` | Readiness. Pings Postgres with a 2-second timeout; 503 `{"status":"unavailable","dependency":"postgres"}` when that fails |
| GET | `/api/v1/tasks` | 200 with a list of tasks | Newest first. Query `limit` 1..100 (20 when omitted or 0) and `offset` 0 or more (default 0) |
| POST | `/api/v1/tasks` | 201 with the task and a `Location` header | Body `{"title": "..."}`, 1..200 characters |
| GET | `/api/v1/tasks/:id` | 200 with the task | |
| PUT | `/api/v1/tasks/:id` | 200 with the task | Body `{"title": "...", "done": true}`. Replaces both fields |
| DELETE | `/api/v1/tasks/:id` | 204, no body | |
| GET | `/api/v1/burn?ms=N` | 200 `{"requested_ms","actual_ms","iterations","cpus"}` | Spends CPU for N ms (default 50, capped at 2 s). Registered only when `ENABLE_BURN_ENDPOINT=true` |

`:id` is a positive integer. The `ingest` binary serves only the two probes; the task
routes are not registered there and return 404. Its `/readyz` answers 503 until the
subscriber is receiving, with the same body as above, so `postgres` in it means the
subscriber.

Every route is listed here. A change to the HTTP surface updates this table in the same
change; `.claude/skills/rest-endpoint/` has the rules for making one.

## Example

```bash
curl -s localhost:8080/api/v1/tasks \
  -H 'Content-Type: application/json' \
  -d '{"title":"ship the microservice"}'
```

```json
{"data":{"id":1,"title":"ship the microservice","done":false,
         "created_at":"2026-09-19T08:12:03Z","updated_at":"2026-09-19T08:12:03Z"}}
```

`make smoke` sends the same kind of requests to a running stack.

## Responses

- A task response is wrapped as `{"data": {...}}`, a list as `{"data": [...]}`. Every
  error is `{"error": "..."}`.
- The probes and `/api/v1/burn` return a bare object, outside the envelope.
- Every response carries an `X-Request-ID` header, echoed from the request when present
  and generated otherwise. The same ID is in that request's log line.

A task:

| Field | Type | Notes |
| --- | --- | --- |
| `id` | integer | Assigned by the database |
| `title` | string | 1..200 characters, stored trimmed, never blank |
| `done` | boolean | `false` on creation |
| `created_at`, `updated_at` | RFC 3339 timestamp | |

## Errors

| Cause | Status | `error` |
| --- | --- | --- |
| Body fails validation | 400 | `invalid request body: ...` |
| Query parameters fail validation | 400 | `invalid query parameters: ...` |
| `:id` is not a positive integer | 400 | `id must be a positive integer` |
| Title is blank after trimming | 400 | `task title must not be blank` |
| `ms` on `/api/v1/burn` is not a non-negative integer | 400 | `ms must be a non-negative integer` |
| Task does not exist | 404 | `task not found` |
| Unknown route | 404 | `route not found` |
| Known route, wrong method | 405 | `method not allowed` |
| Anything else, or a panic | 500 | `internal server error`; the cause is logged with the request ID |
