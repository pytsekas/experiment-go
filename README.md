# experiment-go

A Go REST microservice starter: [Gin](https://gin-gonic.com/) for HTTP, pgx for Postgres,
migrations embedded in the binary with
[golang-migrate](https://github.com/golang-migrate/migrate) as a library, `log/slog`
logging, graceful shutdown, and a Docker / docker-compose workflow driven from the
`Makefile`. A second binary, [`ingest`](#ingest), streams ENTSO-E market documents from
Pub/Sub into BigQuery.

The same images deploy to Google Cloud and AWS (Terraform, kustomize, Flux, k6 load
tests), and a `v*` tag becomes cross-compiled binaries and a multi-arch image on GHCR.

## Documentation

| Document | Covers |
| --- | --- |
| [`docs/application.md`](docs/application.md) | How the two binaries work, with diagrams: packages, request flow, startup, the ingest decision, data model, build and CI |
| [`docs/gcp-infrastructure.md`](docs/gcp-infrastructure.md) | The k3s deployment on Google Cloud: VM, network, identities, Flux, delivery pipeline, operations, cost |
| [`docs/gcp-resources.md`](docs/gcp-resources.md) | Seeing what exists in the GCP project, in the console and with `make gcp-resources` |
| [`deploy/README.md`](deploy/README.md) | The cloud walkthrough phase by phase, with costs, teardown and gotchas |
| [`deploy/terraform/README.md`](deploy/terraform/README.md) | The Terraform contract shared by the GCP and AWS roots |
| [`AGENTS.md`](AGENTS.md) | Conventions and invariants for working in the repo |
| `.claude/skills/rest-endpoint/` | Adding an endpoint or a resource: which layer owns what, and which tests and tables move with it |

## Quick start

Docker and `make` are enough. Go 1.25+ on the host is needed only for `make run`,
`make build` and `make test`.

```bash
make init   # create .env from .env.example, download modules
make up     # build the image, start Postgres and the API (which migrates itself)
make smoke  # sanity-check the running endpoints
make logs   # follow API logs
make down   # stop the stack
```

The API is on <http://localhost:8080>. To iterate without rebuilding the image, run it on
the host against the compose database:

```bash
make up-db   # only Postgres, published on localhost:5432
make run     # the API on the host with text logs and debug level
```

## Endpoints

| Method | Path                 | Description                                   |
| ------ | -------------------- | --------------------------------------------- |
| GET    | `/healthz`           | Liveness — never touches the database         |
| GET    | `/readyz`            | Readiness — pings Postgres, 503 when it's out |
| GET    | `/api/v1/tasks`      | List tasks, newest first (`?limit=20&offset=0`, max 100) |
| POST   | `/api/v1/tasks`      | Create a task — 201                           |
| GET    | `/api/v1/tasks/:id`  | Fetch one task                                |
| PUT    | `/api/v1/tasks/:id`  | Replace a task (`title` and `done`)           |
| DELETE | `/api/v1/tasks/:id`  | Delete a task — 204                           |
| GET    | `/api/v1/burn?ms=N`  | Burns CPU for N ms — only when `ENABLE_BURN_ENDPOINT=true` |

```bash
curl -s localhost:8080/api/v1/tasks \
  -H 'Content-Type: application/json' \
  -d '{"title":"ship the microservice"}'
```

```json
{"data":{"id":1,"title":"ship the microservice","done":false,
         "created_at":"2026-09-19T08:12:03Z","updated_at":"2026-09-19T08:12:03Z"}}
```

Successful `/api/v1` responses are wrapped in `{"data": ...}` and errors in
`{"error": "..."}`: a blank or over-long title is a 400, an unparsable id a 400, an
unknown id a 404. The probes are outside the envelope: `/healthz` returns
`{"status":"ok","version":"..."}` and `/readyz` returns `{"status":"ready"}` or a 503
naming the dependency that is down. Every response carries an `X-Request-ID` header
(echoed from the request when present), which also appears in that request's log line.

## Layout

```
cmd/api/, cmd/ingest/     the two entrypoints
internal/                 config, logger, database, migrator, httpapi,
                          task (API domain), consumption (ingest domain)
migrations/               SQL pairs + embed.go (//go:embed *.sql)
deploy/terraform/         gcp/ and aws/ roots with the same contract
deploy/k8s/               kustomize base + overlays for gke, eks and k3s
deploy/flux/              what Flux deploys to the k3s cluster, and in which order
make/                     gcp.mk, aws.mk, k8s.mk, included by the Makefile
loadtest/k6/              smoke, load and stress scripts + a Job to run them in-cluster
.github/workflows/        ci.yml, publish.yml, release.yml
docs/                     the documents above, plus design specs and plans
```

Requests flow handler → `task.Service` (business rules) → `task.Repository` (SQL) →
Postgres. Both are interfaces, so handlers and the service are tested against stubs, with
no database. A new resource copies the `task` package and registers its handlers in
`internal/httpapi/router.go`. Package by package:
[`docs/application.md`](docs/application.md#code-layout).

## Make targets

`make` prints every target with a description. The local ones beyond the quick start
(migration and cloud targets are in their sections below):

| Target                        | What it does                                        |
| ----------------------------- | --------------------------------------------------- |
| `make restart`                | Rebuild and restart only the API container          |
| `make ps` / `make psql`       | Stack status / psql shell on the compose database   |
| `make build`                  | Static binaries into `bin/api` and `bin/ingest`     |
| `make test` / `make test-race`| Tests, without or with the race detector            |
| `make cover`                  | Coverage report (`coverage.html`)                   |
| `make lint` / `make lint-fix` | golangci-lint (installed into `bin/` on first use)  |
| `make check`                  | fmt-check, vet, lint, check-api-deps, test — same as CI |
| `make docker-build`           | Build both production images                        |

## Configuration

All configuration comes from the environment (see `.env.example`). `make up` and
`make run` load `.env` automatically.

| Variable                 | Default       | Notes                                     |
| ------------------------ | ------------- | ----------------------------------------- |
| `APP_ENV`                | `development` | `production` puts Gin in release mode      |
| `HTTP_HOST` / `HTTP_PORT` | `0.0.0.0` / `8080` | Listen address                       |
| `HTTP_READ_TIMEOUT` / `HTTP_WRITE_TIMEOUT` / `HTTP_IDLE_TIMEOUT` | `10s` / `15s` / `60s` | |
| `HTTP_SHUTDOWN_TIMEOUT`  | `15s`         | Drain window for in-flight requests        |
| `LOG_LEVEL`              | `info`        | `debug` / `info` / `warn` / `error`        |
| `LOG_FORMAT`             | `json`        | `json` for prod, `text` for local reading  |
| `DATABASE_URL`           | —             | Full DSN; wins over the `POSTGRES_*` vars  |
| `POSTGRES_HOST/PORT/USER/PASSWORD/DB` | — | Used to compose the DSN               |
| `POSTGRES_SSLMODE`       | `disable`     | Set it for anything but a local database   |
| `DB_MAX_CONNS` / `DB_MIN_CONNS` | `10` / `1` | pgx pool bounds                        |
| `DB_MAX_CONN_LIFETIME`   | `1h`          | Recycle connections after this long        |
| `DB_CONNECT_TIMEOUT`     | `10s`         | Startup ping budget                        |
| `MIGRATE_ON_START`       | `false`       | Apply migrations on boot; compose sets it  |
| `ENABLE_BURN_ENDPOINT`   | `false`       | Exposes the CPU-burn endpoint for load tests |
| `PUBSUB_SUBSCRIPTION`    | —             | Ingest, required: pull subscription id     |
| `INGEST_MAX_OUTSTANDING` | `1`           | Ingest: unacked messages held at once      |
| `BQ_PROJECT`             | —             | Ingest: BigQuery project; empty uses the runtime project |
| `BQ_DATASET` / `BQ_TABLE`| — / `readings`| Ingest: destination table; the dataset is required |
| `QUARANTINE_BUCKET`      | —             | Ingest, required: GCS bucket for permanently failed payloads |
| `INGEST_BATCH_ROWS`      | `5000`        | Ingest: rows per BigQuery Storage Write append |

Both binaries fail fast on invalid configuration, and the API also when Postgres is
unreachable (ingest needs no Postgres), so a bad deploy never reports itself as healthy.

## Docker

`Dockerfile` has a Go builder stage and two final targets, both running as uid 10001:

| Target | Base | Binary | Size (layers) |
| --- | --- | --- | --- |
| `api` (last stage, so a plain `docker build` gives this) | `scratch` + CA certificates | `/api` | about 18 MB |
| `ingest` | `gcr.io/distroless/static-debian12:nonroot` | `/ingest` | about 61 MB on disk, 13.7 MB compressed |

The binaries are built with `-tags nomsgpack` (gin's unused MessagePack binding, about
6 MB; build arg `GO_TAGS`, same default as the Makefile), `-trimpath` and the version
stamped in via `-ldflags`. The `api` image has **no shell and no `HEALTHCHECK`** (probe
`/healthz` from the orchestrator), so use `make logs` or `make psql` instead of `make sh`.

```bash
make docker-build              # experiment-go:<git describe> + :latest, and experiment-go-ingest:...
make docker-images             # see what got tagged
DOCKER_IMAGE=ghcr.io/pytsekas/experiment-go make docker-build docker-push
```

The container needs a Postgres it can reach, and `localhost` inside a container is the
container itself, so pick one of these:

```bash
make up                             # simplest: compose runs db + api together
make up-db && make docker-run       # db published on the host, reached via host.docker.internal
make up-db && make docker-run-net   # image joined to the compose network, db as "db"
make migrate-docker cmd=version     # the same image is the migration tool
```

The targets are thin wrappers; the raw `docker run` commands are in the `Makefile`.
Without any database configuration the container exits immediately with
`fatal: config: DATABASE_URL (or POSTGRES_*) must be set` — that is the fail-fast check
working, not a broken image.

## Migrations

Migrations are SQL pairs in `migrations/`, compiled into the binary with `//go:embed`
and applied by golang-migrate used **as a library** (`internal/migrator`): no separate
migration image, no mounted directory, no CLI to install. The binary is the migration
tool:

```bash
api migrate up             # apply everything pending
api migrate down [n|all]   # roll back n migrations (default 1)
api migrate version        # current version, and whether it is dirty
api migrate force <v>      # clear a dirty state after fixing a failed migration
```

Through make (which fills in the DSN from `.env`):

```bash
make migrate-new name=add_task_owner   # create migrations/00000N_add_task_owner.{up,down}.sql
make migrate-up
make migrate-down n=2                  # or n=all
make migrate-version
make migrate-force version=1
make migrate-docker cmd=up             # run it inside the container image instead
```

**On boot:** with `MIGRATE_ON_START=true` (what `make up` and `make run` set) the service
applies pending migrations before it starts listening, under a Postgres advisory lock, so
replicas starting at once serialise instead of colliding. The image ships with it `false`:
for production the safer shape is a release step, init container or Job running
`api migrate up` (same image, same embedded SQL), so a schema change is an explicit,
observable deploy phase rather than a side effect of every pod restart.

`internal/migrator` is the only place that knows about golang-migrate, so swapping in
[goose](https://github.com/pressly/goose) or [tern](https://github.com/jackc/tern) means
rewriting one file; the SQL files and the `api migrate ...` interface stay.

## Ingest

The `ingest` binary (`cmd/ingest`, built to `bin/ingest`) pulls ENTSO-E market documents
from a Pub/Sub subscription and appends their readings to BigQuery through the Storage
Write API. It needs no database and serves only `/healthz` and `/readyz` (ready once the
subscriber is receiving). Each document is streamed through a decoder-based parser, so
memory stays proportional to one batch of readings rather than the whole document.

- A payload the parser rejects is acknowledged and parked in a GCS quarantine bucket, under
  a key with a timestamp and a digest of the message id, instead of being retried forever.
- A transient storage failure nacks the message, so Pub/Sub redelivers it. Duplicate rows
  from a retry are resolved by the `readings_current` view, not prevented at write time.

A registry maps a document's root element and namespace to its parser. A document that
matches nothing registered is quarantined. A new format is one file in
`internal/consumption/xmlfmt` plus one line in `cmd/ingest/main.go`.

| Root element | Namespace | Parser |
| --- | --- | --- |
| `GL_MarketDocument` | `…451-6:generationloaddocument:3:0` | `xmlfmt.ESMP` |
| `EnergyAccount_MarketDocument` | `…451-4:energyaccountdocument:4:0` | `xmlfmt.EnergyAccount` |

Every format normalises onto one `Reading` row per stated quantity, keyed by metering
point, interval, `direction` (`consumption` or `production`) and `measure` (`gross`, what
the meter registered, or `net`, after the source netted the two directions). Net values
are carried from the document, never recomputed, and an omitted quantity produces no row.
The decision flow, delivery guarantees, the reading's columns and the reasons behind these
rules are in [`docs/application.md`](docs/application.md#the-ingest-worker); the variables
are in [Configuration](#configuration).

One open limit: a document may state the same metering point and interval twice (three
meters in the sample do, a full series plus a net-only restatement). `Service.Ingest`
stamps one `ingested_at` per message, so those rows tie in the `readings_current` view and
which one it surfaces is unspecified. In the samples the restated values are identical; a
source restating *different* values would need a deterministic tie-break (a document-order
column) that does not exist yet.

```bash
make ingest-deploy                  # Terraform: pull subscription, dataset, quarantine bucket
make ingest-publish file=doc.xml    # publish one document to the upstream topic
make ingest-smoke                   # publish the golden file and wait for its rows
make ingest-destroy                 # delete the ingest layer incl. BigQuery data (asks for DELETE)
make bq-readings                    # query the deduplicated readings_current view
```

The API and ingest are separate binaries, and the API links no Google Cloud or gRPC
libraries: `make check-api-deps` (part of `make check` and CI) fails if `cmd/api` ever
does.

## Google Cloud, AWS, Kubernetes and load tests

Infrastructure is Terraform in `deploy/terraform/`, one root per cloud with an identical
variable and output contract, so the setup can be reused for any container + database app.
[`deploy/README.md`](deploy/README.md) walks through it with costs, teardown and the
gotchas that actually bite. These targets create billable resources. The short version:

```bash
make gcp-bootstrap                 # APIs + image repo            (AWS: make aws-bootstrap)
make sql-create                    # cheapest Cloud SQL Postgres  (AWS: make aws-sql-create)
make image-push                    # linux/amd64 image            (AWS: make aws-image-push)
make run-deploy && make run-smoke  # Cloud Run + k6 smoke         (AWS: make aws-ecs-deploy aws-ecs-smoke)
make gke-create                    # cheap zonal cluster, spot    (AWS: make aws-eks-create)
make k8s-deploy                    # kustomize overlay + Job      (AWS: make k8s-deploy CLOUD=aws)
make loadtest-stress BASE_URL=$(make -s k8s-url)   # watch the HPA react
make teardown-all                  # Run, GKE, SQL and the k3s VM (AWS: make aws-teardown-all)
```

k3s on one Compute Engine VM, reached over IAP and deployed by Flux:

```bash
make k3s-create           # VM, VPC, static IP, plus the data disk and DB credential
make k3s-kubeconfig       # kubeconfig into ~/.kube/k3s-experiment-go.yaml (mode 600)
make k3s-tunnel           # IAP tunnel to the k3s API on localhost:16443 (keep it running)
make k3s-flux-bootstrap   # Flux from this repo; needs the tunnel and a GitHub token exported
make k3s-smoke            # make smoke against the static IP (make k3s-ip prints it)
make k3s-replace          # recreate the VM in place
make k3s-destroy          # delete the VM and network; the data disk and DB credential stay
make k3s-data-destroy     # delete the data disk and DB credential (asks for DELETE; k3s-destroy first)
make k3s-teardown         # delete everything this deploy created, ingest included (one DELETE prompt)
```

Bring-up order, rebuild and teardown levels are in
[`docs/gcp-infrastructure.md`](docs/gcp-infrastructure.md#operating-it).
`make gcp-config` / `make aws-config` show the resolved settings, and
`make gcp-resources PROJECT_ID=x` lists what exists in a project (read-only).

## CI

`ci.yml` runs on every pull request, and `publish.yml` calls it on every push to `main`
that changes more than `deploy/`, `docs/` or Markdown files, then pushes both images to
GHCR. CI checks module tidiness, formatting, `go vet`, that `cmd/api` links no cloud
libraries, golangci-lint and race-enabled tests, then builds the Docker images and asserts
the binary exits non-zero when required configuration is missing. `make check` runs the
lint-and-test half locally. Workflow by workflow:
[`docs/application.md`](docs/application.md#ci-and-delivery).

## Releases

`release.yml` turns a version tag into a release:

```bash
git tag v1.2.3 && git push origin v1.2.3
```

That publishes

- **binaries** for `linux/amd64`, `linux/arm64`, `darwin/amd64` and `darwin/arm64`, built
  with `make build` so the `-trimpath` and version ldflags stay defined in one place,
  packed as `experiment-go_<version>_<os>_<arch>.tar.gz` with a `SHA256SUMS` file;
- a **multi-arch image** (`linux/amd64,linux/arm64`) as
  `ghcr.io/<owner>/experiment-go:<version>` and `:latest`;
- a **GitHub Release** with generated notes, the archives and the image reference.

A tag containing a hyphen (`v1.2.3-rc.1`) is published as a pre-release. Running the
workflow manually (`workflow_dispatch`) builds everything under a throwaway
`0.0.0-dev.<run>` version and publishes nothing, which is how to test a workflow change
without cutting a tag. The linux/amd64 binary is smoke-tested the same way the image is in
CI: started with no database, it must exit non-zero.

Locally, `make build` stamps the version from `git describe --tags --always --dirty`, so
`api` and `/healthz` report the same version string the release does.
