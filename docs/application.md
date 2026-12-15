# Application

How experiment-go works: its two binaries, the code behind them, and how a commit becomes
an image. Where it runs is a separate document,
[gcp-infrastructure.md](gcp-infrastructure.md). Command reference and the full
configuration table are in the [README](../README.md).

- [At a glance](#at-a-glance)
- [Code layout](#code-layout)
- [The API](#the-api)
- [The ingest worker](#the-ingest-worker)
- [Configuration](#configuration)
- [Build and images](#build-and-images)
- [CI and delivery](#ci-and-delivery)
- [Testing](#testing)
- [Local development](#local-development)

## At a glance

One Go module builds two binaries. They share configuration loading, logging and the HTTP
server, and nothing else.

| | `api` | `ingest` |
| --- | --- | --- |
| Entry point | `cmd/api` | `cmd/ingest` |
| Job | REST API for the `tasks` resource; also the migration tool (`api migrate ...`) | Moves ENTSO-E market documents from Pub/Sub into BigQuery |
| Talks to | Postgres | Pub/Sub, BigQuery, Cloud Storage |
| HTTP surface | `/healthz`, `/readyz`, `/api/v1/...` | `/healthz`, `/readyz` only |
| Needs a database | Yes | No |
| Cloud client libraries | None, and `make check-api-deps` keeps it that way | Pub/Sub, BigQuery, Cloud Storage |
| Image | `scratch`, about 18 MB | distroless static, about 61 MB on disk (13.7 MB compressed) |

```mermaid
flowchart LR
    client["HTTP client"]
    publisher["Upstream publisher"]

    subgraph app["experiment-go"]
        api["api<br/>REST API and migrations"]
        ingest["ingest<br/>pull worker"]
    end

    pg[("Postgres<br/>tasks table")]
    topic[["Pub/Sub topic<br/>energy-consumption"]]
    bq[("BigQuery<br/>energy.readings")]
    gcs[("Cloud Storage<br/>quarantine bucket")]

    client -->|"HTTP"| api
    api -->|"SQL over pgx"| pg
    publisher -->|"XML market documents"| topic
    topic -->|"pull subscription"| ingest
    ingest -->|"Storage Write API"| bq
    ingest -->|"rejected payloads"| gcs
```

The two halves do not call each other. The API knows nothing about readings and the ingest
worker never opens a Postgres connection, which is why they ship as separate images and
scale separately.

## Code layout

| Package | Responsibility |
| --- | --- |
| `cmd/api` | Wires config, logger, pool, service and router; implements `api migrate up\|down\|version\|force` |
| `cmd/ingest` | Wires config, logger, BigQuery sink, quarantine, parsers and the Pub/Sub subscriber |
| `internal/config` | Reads the environment, applies defaults, validates per role (`RoleAPI` or `RoleIngest`) |
| `internal/logger` | Builds the `slog` handler: `json` or `text`, level from the environment |
| `internal/database` | Builds the `pgxpool` pool and pings it |
| `internal/migrator` | Runs golang-migrate as a library over the embedded SQL |
| `internal/task` | The `tasks` domain: model, `Service` (business rules), `Repository` contract, Postgres implementation |
| `internal/httpapi` | Gin router, middleware, handlers, response envelope, server start and graceful stop |
| `internal/consumption` | The ingest domain: `Reading`, the `Parser` and `Sink` contracts, the parser registry, the ingest service |
| `internal/consumption/xmlfmt` | One streaming parser per document format |
| `internal/consumption/bqsink` | BigQuery Storage Write sink and its error classification |
| `internal/consumption/pull` | Pub/Sub receive loop and the ack/nack decision |
| `internal/consumption/quarantine` | Writes rejected payloads to a Cloud Storage bucket |
| `migrations` | SQL migration pairs, embedded with `//go:embed` |

Arrows mean "imports". The left half is the API, the right half is ingest; `config`, `logger`
and `httpapi` are the shared middle.

```mermaid
flowchart TD
    cmdapi["cmd/api"]
    cmdingest["cmd/ingest"]

    database["internal/database"]
    migrator["internal/migrator"]
    task["internal/task"]
    migrations["migrations"]

    config["internal/config"]
    logger["internal/logger"]
    httpapi["internal/httpapi"]

    consumption["internal/consumption"]
    xmlfmt["consumption/xmlfmt"]
    bqsink["consumption/bqsink"]
    pull["consumption/pull"]
    quarantine["consumption/quarantine"]

    cmdapi --> database
    cmdapi --> migrator
    cmdapi --> task
    cmdapi --> config
    cmdapi --> logger
    cmdapi --> httpapi

    cmdingest --> config
    cmdingest --> logger
    cmdingest --> httpapi
    cmdingest --> consumption
    cmdingest --> xmlfmt
    cmdingest --> bqsink
    cmdingest --> pull
    cmdingest --> quarantine

    database --> config
    migrator --> migrations
    httpapi --> config
    httpapi --> task
    xmlfmt --> consumption
    bqsink --> consumption
    pull --> consumption
```

`internal/httpapi` imports `internal/task` for the handlers, so the ingest binary compiles
that package too, but it passes no task service and the router then leaves the `/api/v1/tasks`
routes unregistered.

## The API

### Endpoints

| Method | Path | Result |
| --- | --- | --- |
| GET | `/healthz` | 200 `{"status":"ok","version":"..."}`. Never touches the database |
| GET | `/readyz` | 200 `{"status":"ready"}`, or 503 naming `postgres` when a 2-second ping fails |
| GET | `/api/v1/tasks?limit=20&offset=0` | 200, newest first. `limit` 1..100, `offset` 0 or more |
| POST | `/api/v1/tasks` | 201 with a `Location` header. Body `{"title": "..."}`, 1..200 characters |
| GET | `/api/v1/tasks/:id` | 200 or 404 |
| PUT | `/api/v1/tasks/:id` | 200 or 404. Body `{"title": "...", "done": true}` |
| DELETE | `/api/v1/tasks/:id` | 204 or 404 |
| GET | `/api/v1/burn?ms=N` | Spends CPU for N ms, capped at 2 s. Registered only when `ENABLE_BURN_ENDPOINT=true` |

Successful task responses are wrapped as `{"data": ...}` and every error as
`{"error": "..."}`. The probes and `/api/v1/burn` return a bare object instead.

### How a request is handled

A request passes through three middleware, then a handler, then the service, then the
repository. Each layer has one job:

- **Middleware** attaches a request ID (taken from `X-Request-ID` or generated), logs one
  structured line when the request finishes, and turns a panic into a 500.
- **Handler** does transport work: binds and validates JSON and query parameters, parses the
  id, maps errors to status codes.
- **Service** owns business rules. It trims the title and rejects a blank one before any SQL
  runs.
- **Repository** owns SQL and maps "no rows" to `ErrNotFound`.

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant M as Middleware
    participant H as Task handler
    participant S as task.Service
    participant R as PostgresRepository
    participant DB as Postgres

    C->>M: POST /api/v1/tasks
    Note over M: attach request ID, start timer
    M->>H: matched route
    H->>H: bind JSON, check title length
    alt body is invalid
        H-->>M: 400 error envelope
    else body is valid
        H->>S: Create
        S->>S: trim title, reject blank
        S->>R: Create
        R->>DB: INSERT ... RETURNING
        DB-->>R: new row
        R-->>S: Task
        S-->>H: Task
        H-->>M: 201 data envelope and Location
    end
    Note over M: log method, path, status, duration, request ID
    M-->>C: response with X-Request-ID
```

### Errors

| Cause | Status |
| --- | --- |
| Body or query parameters fail validation | 400 |
| `:id` is not a positive integer | 400 |
| Title is blank after trimming (`task.ErrInvalidTitle`) | 400 |
| Task does not exist (`task.ErrNotFound`) | 404 |
| Unknown route | 404 |
| Known route, wrong method | 405 |
| Any other error, or a panic | 500, logged with the request ID; the client sees only `internal server error` |

The title rule is enforced three times, each a backstop for the one before: the Gin binding
tag (length), the service (blank after trim), and a `CHECK` constraint in the table.

### Liveness and readiness

`/healthz` answers from memory and `/readyz` pings Postgres. The split matters under an
orchestrator: if liveness depended on the database, a short database outage would restart
every pod at once. With the split, pods only leave the load balancer and return when the
database does.

### Startup and shutdown

```mermaid
flowchart TD
    start(["process start"]) --> cfg["Load and validate config<br/>from the environment"]
    cfg -->|"invalid"| fatal(["print fatal: ... to stderr, exit 1"])
    cfg -->|"ok"| cmd{"Arguments?"}
    cmd -->|"migrate ..."| mig(["run the migration command, exit"])
    cmd -->|"none"| onstart{"MIGRATE_ON_START?"}
    onstart -->|"true"| up["Apply pending migrations<br/>under a Postgres advisory lock"]
    onstart -->|"false"| pool["Open the pgx pool and ping"]
    up -->|"failed"| fatal
    up -->|"ok"| pool
    pool -->|"unreachable"| fatal
    pool -->|"ok"| serve["Serve HTTP"]
    serve -->|"SIGINT or SIGTERM"| drain["Stop accepting connections,<br/>drain in-flight requests within<br/>HTTP_SHUTDOWN_TIMEOUT"]
    drain --> stop(["exit 0"])
```

Any startup failure exits non-zero, so a bad deploy never reports itself healthy.

### Data model

One table, created by `migrations/000001_create_tasks_table.up.sql`:

```mermaid
erDiagram
    TASKS {
        bigserial id PK
        text title "not blank after trim"
        boolean done "default false, indexed"
        timestamptz created_at "default now()"
        timestamptz updated_at "default now()"
    }
```

### Migrations

Migrations are SQL pairs (`NNNNNN_name.up.sql` and `.down.sql`) compiled into the binary, so
the API image is also the migration tool:

```bash
api migrate up             # apply everything pending
api migrate down [n|all]   # roll back n migrations (default 1)
api migrate version        # current version, and whether it is dirty
api migrate force <v>      # clear a dirty state after fixing a failed migration
```

Two ways to run them:

| Mode | Where it is used | How |
| --- | --- | --- |
| On boot | docker-compose, `make run`, Cloud Run | `MIGRATE_ON_START=true`; an advisory lock makes concurrent starts safe |
| As a separate step | Kubernetes, including the k3s deploy | A Job running `api migrate up` that must succeed before the API rolls out |

## The ingest worker

The worker holds one streaming pull connection to a Pub/Sub subscription. Each message is
one XML market document. The worker parses it, appends its readings to BigQuery, and then
tells Pub/Sub what to do with the message.

### What happens to a message

```mermaid
flowchart TD
    msg["Pub/Sub message:<br/>one XML document"] --> root["Read the root element"]
    root --> known{"Parser registered for this<br/>root element and namespace?"}
    known -->|"no"| perm["Permanent failure"]
    known -->|"yes"| parse["Parser streams the document and<br/>emits a batch of readings"]
    parse --> valid{"Well-formed, and every<br/>reading passes validation?"}
    valid -->|"no"| perm
    valid -->|"yes"| write["Append the batch to BigQuery"]
    write --> result{"Append result"}
    result -->|"ok, more to read"| parse
    result -->|"ok, document finished"| ack["Ack<br/>logged as outcome=stored"]
    result -->|"transient"| nack["Nack<br/>logged as outcome=retry"]
    result -->|"anything else"| perm
    perm --> park["Write the raw payload<br/>to the quarantine bucket"]
    park --> ackq["Ack<br/>logged as outcome=quarantined"]
    nack --> redeliver["Pub/Sub redelivers with backoff,<br/>then dead-letters the message"]
```

The decision has three outcomes:

| Outcome | When | Effect |
| --- | --- | --- |
| `stored` | Every batch was appended | Ack |
| `retry` | The failure may clear by itself: BigQuery answered unavailable, deadline exceeded, resource exhausted, internal or cancelled; or the worker is shutting down | Nack. Pub/Sub redelivers |
| `quarantined` | Retrying can only fail again: unknown format, malformed XML, an invalid reading, a schema mismatch, a missing permission | The payload is written to the quarantine bucket with the message id and the reason as object metadata, then the message is acked |

If the quarantine write itself fails, the error is logged and the message is still acked.

### Delivery guarantees

- **At least once.** A retry re-appends batches that an earlier attempt had already written.
  The table is append-only, and the `readings_current` view picks the latest row per key, so
  queries see each reading once.
- **A killed worker loses nothing.** A message that was in flight is not acked, so Pub/Sub
  redelivers it to the next pod.
- **A broken schema is silent.** A descriptor mismatch counts as permanent, so an image that
  writes a column the table does not have quarantines and acks every message. Apply the
  Terraform change first, then deploy the image. `deploy/README.md` Phase 4 has the details.
- **One message at a time.** The subscriber uses one stream and `INGEST_MAX_OUTSTANDING=1`
  by default. Beyond the raw message itself, memory holds about one batch of parsed
  readings (`INGEST_BATCH_ROWS`, default 5000) at a time, however large the document is.

### Document formats

A registry maps a root element and its namespace to a parser.

| Root element | Standard | Parser | Rows per point |
| --- | --- | --- | --- |
| `GL_MarketDocument` | ESMP generation and load, 451-6 | `xmlfmt.ESMP` | 1, always `gross` |
| `EnergyAccount_MarketDocument` | Energy account, 451-4 | `xmlfmt.EnergyAccount` | Up to 4: `in`, `out`, `netIn`, `netOut` |

Adding a format is one file in `internal/consumption/xmlfmt` that implements
`consumption.Parser`, plus one registration line in `cmd/ingest/main.go`.

### The reading

Every format is normalised onto one row shape. `bqsink.TableSchema()` in Go and the
Terraform `warehouse` module define the same ten columns and must change together.

```mermaid
erDiagram
    READINGS {
        string metering_point_id "view key, clustering"
        timestamp interval_start "view key, daily partition"
        integer resolution_sec
        float value
        string unit
        string quality "measured, estimated or missing"
        string direction "view key: consumption or production"
        string measure "view key: gross or net"
        string source_message_id "Pub/Sub message id"
        timestamp ingested_at "latest wins in the view"
    }
```

Query `readings_current`, not `readings`. The view keeps the most recently ingested row for
each combination of metering point, interval start, direction and measure.

Two rules that are easy to break:

- **Never derive a quantity the document states.** Net values are carried, not computed. A
  real document reports `out=201.367` with `netOut=71.917` for the same point.
- **An absent quantity produces no row.** It is not written as zero.

### Readiness and shutdown

`/readyz` returns 503 until the subscriber is about to start receiving, then 200. On SIGTERM
the receive context is cancelled, an in-flight message is nacked, and both the HTTP server
and the subscriber stop.

## Configuration

Everything comes from environment variables, with defaults in `internal/config/config.go`.
The complete table is in the [README](../README.md#configuration). What each binary
refuses to start without:

| Binary | Required | Notable defaults |
| --- | --- | --- |
| `api` | `DATABASE_URL`, or at least `POSTGRES_HOST` (the other `POSTGRES_*` variables have defaults) | `HTTP_PORT=8080`, `DB_MAX_CONNS=10`, `MIGRATE_ON_START=false`, `ENABLE_BURN_ENDPOINT=false` |
| `ingest` | `PUBSUB_SUBSCRIPTION`, `BQ_DATASET`, `QUARANTINE_BUCKET` | `BQ_TABLE=readings`, `INGEST_MAX_OUTSTANDING=1`, `INGEST_BATCH_ROWS=5000` |

Logs are one JSON object per line on stdout (`LOG_FORMAT=text` for local reading). DSNs,
passwords and request bodies are never logged.

## Build and images

Both binaries are static (`CGO_ENABLED=0`), built with `-trimpath`, `-tags nomsgpack` (drops
Gin's unused MessagePack binding, about 6 MB) and the version stamped in with `-ldflags`.
`/healthz` reports that version.

```mermaid
flowchart LR
    src["Source tree"] --> builder["builder stage<br/>golang:1.25-alpine"]
    builder -->|"api binary, CA certificates,<br/>passwd entry"| apiimg["api image<br/>FROM scratch"]
    builder -->|"ingest binary"| ingimg["ingest image<br/>distroless static, nonroot"]
```

Both images run as uid 10001. The `api` image has no shell and no `HEALTHCHECK`; the
orchestrator probes `/healthz`. A plain `docker build` produces the `api` image because it
is the last stage; `--target ingest` produces the other.

## CI and delivery

```mermaid
flowchart TD
    pr["Pull request"] --> ci["ci.yml"]
    push["Push to main that touches<br/>more than deploy/, docs/ or *.md"] --> publish["publish.yml"]
    publish --> cicall["calls ci.yml"]
    cicall -->|"green"| ghcr["Build and push both images to GHCR,<br/>tagged main-RUN-SHA7"]
    ghcr --> flux["Flux in the cluster sees the new tag<br/>and rolls it out"]
    tag["Tag v*"] --> release["release.yml:<br/>binaries, multi-arch image, GitHub Release"]
```

| Workflow | Trigger | What it does |
| --- | --- | --- |
| `ci.yml` | Pull requests, and called by `publish.yml` | `go mod tidy` check, gofmt, vet, `make check-api-deps`, golangci-lint, race tests, then builds each image and asserts it exits non-zero without configuration |
| `publish.yml` | Push to `main`, except commits that touch only `deploy/**`, `docs/**` or `*.md` | Runs CI, then pushes `ghcr.io/pytsekas/experiment-go` and `ghcr.io/pytsekas/experiment-go-ingest` for `linux/amd64` |
| `release.yml` | A `v*` tag | Cross-compiled binaries, a multi-arch image and a GitHub Release |

What happens after the image is pushed, and why Flux's own commits do not start another
publish run, is in [gcp-infrastructure.md](gcp-infrastructure.md#delivery-pipeline).

`make check` runs the lint and test half of CI locally and must pass before work is called
done.

## Testing

The default test run needs no database and no cloud account. One opt-in test in
`internal/consumption/bqsink` (`go test -tags integration`) writes to a real BigQuery
dataset and proves that the Go and Terraform schemas agree.

- Handlers are tested against a stub service, the service against a stub repository. Both
  stubs fail the test on any method the test did not configure, so a request that should be
  rejected early cannot pass by accident.
- Ingest is tested with stub parsers, sinks and quarantine writers; the parsers run against
  the XML files in `internal/consumption/xmlfmt/testdata`.
- Repository SQL has no automated test. Verify it by hand with `make up` and `make smoke`.

```bash
make check       # fmt-check, vet, lint, check-api-deps, test
make test-race   # race detector
make cover       # coverage.html
```

## Local development

Docker and `make` are enough; Go on the host is needed only for `make run`, `make build`
and `make test`.

```bash
make init    # create .env from .env.example, download modules
make up      # build the image, start Postgres and the API (the API migrates itself)
make smoke   # curl the probes, create and list a task
make run     # run the API on the host against the compose database, text logs
make down    # stop the stack
```

The ingest worker needs a real Pub/Sub subscription, BigQuery dataset and bucket, so it has
no compose setup. Its logic is covered by the unit tests; end to end it is checked against
the deployed worker with `make ingest-smoke`.
