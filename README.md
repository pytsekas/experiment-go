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
| [`docs/api.md`](docs/api.md) | The HTTP API: endpoints, request and response formats, errors |
| [`docs/application.md`](docs/application.md) | How the two binaries work, with diagrams: packages, request flow, startup, the ingest decision, data model, build and CI |
| [`docs/infrastructure.md`](docs/infrastructure.md) | Where it runs (compose, k3s, Cloud Run, GKE, AWS), the cloud commands, load tests, and the index of the deeper infrastructure documents |
| [`docs/gcp-infrastructure.md`](docs/gcp-infrastructure.md) | The k3s deployment on Google Cloud: VM, network, identities, Flux, delivery pipeline, operations, cost |
| [`deploy/README.md`](deploy/README.md) | The cloud walkthrough phase by phase, with costs, teardown and gotchas |
| [`AGENTS.md`](AGENTS.md) | Conventions and invariants for working in the repo |
| `.claude/skills/rest-endpoint/` | Adding an endpoint or a resource: which layer owns what, and which tests and tables move with it |

## Running the app

### With Docker Compose

Needs Docker with the compose plugin, and `make`. Ports 8080 and 5432 must be free on the
host. Postgres and the API start together, and the API migrates the database on boot.

```bash
git clone https://github.com/pytsekas/experiment-go.git && cd experiment-go
make up      # build the image, start Postgres and the API
make smoke   # check it: both probes, create a task, list the tasks
```

The API is on <http://localhost:8080>: two health probes and a `tasks` resource under
`/api/v1`, documented in [`docs/api.md`](docs/api.md). If `make smoke` reports a refused
connection, the API is still starting; run it again a second later.

```bash
make logs        # follow the API logs
make ps          # container status
make psql        # psql shell on the database
make restart     # rebuild and restart only the API after a code change
make down        # stop; the database volume is kept
make down-hard   # stop and delete the database volume
```

It runs without a `.env` file. To change the ports (`HTTP_PORT`, `POSTGRES_PORT`), the log
format or the database login, copy `.env.example` to `.env` and edit it; `make` loads it
on every run ([Configuration](#configuration)).

### On the host with Go

Needs Go 1.25+ as well. Only Postgres runs in Docker, so a code change needs no image
rebuild.

```bash
make init    # create .env if it is missing, download the Go modules
make up-db   # only Postgres, published on localhost:5432
make run     # the API on the host: migrates, text logs, debug level; Ctrl-C stops it
```

`make run` and the compose `api` container both listen on port 8080, so run `make down`
first if `make up` is still up.

### Other ways

- **The built image on its own**, against a Postgres you provide: [Docker](#docker).
- **The ingest worker** needs a Pub/Sub subscription, a BigQuery dataset and a bucket, so
  it has no local setup and runs in the cluster: [Ingest](#ingest).
- **In the cloud.** k3s on one Compute Engine VM, with Flux deploying Postgres, the
  migration Job, the API and the ingest worker from this repo. These targets create
  billable resources and each takes `PROJECT_ID=<your project>`:

  ```bash
  make gcp-bootstrap        # once: enable the APIs, create the image repository
  make ingest-deploy        # Pub/Sub subscription, BigQuery dataset, quarantine bucket
  make k3s-create           # the VM, its network and the data disk; first boot takes about a minute
  make k3s-kubeconfig       # fetch the kubeconfig
  make k3s-tunnel           # tunnel to the cluster API; keep it open in a second terminal
  export GITHUB_TOKEN=...   # a GitHub personal access token, in your own terminal only
  make k3s-flux-bootstrap   # install Flux, which then deploys everything
  make k3s-smoke            # once Flux has rolled it out: the smoke check on the VM's public IP
  ```

  Prerequisites, what is deployed right now, teardown, and the Cloud Run, GKE and AWS
  alternatives are in [`docs/infrastructure.md`](docs/infrastructure.md).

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
docs/                     the documents above, plus design specs
```

Requests flow handler → `task.Service` (business rules) → `task.Repository` (SQL) →
Postgres. Both are interfaces, so handlers and the service are tested against stubs, with
no database. A new resource copies the `task` package and registers its handlers in
`internal/httpapi/router.go`. Package by package:
[`docs/application.md`](docs/application.md#code-layout).

## Make targets

`make` prints every target with a description. The ones for building and checking the
code (running it is [above](#running-the-app), migration targets are below, cloud targets
in [`docs/infrastructure.md`](docs/infrastructure.md)):

| Target                        | What it does                                        |
| ----------------------------- | --------------------------------------------------- |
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
