# experiment-go

One Go module, two binaries. `cmd/api` is a Gin REST service for a `tasks` resource on
Postgres (pgx) and is also the migration tool (`api migrate ...`). `cmd/ingest` pulls
ENTSO-E market documents from Pub/Sub into BigQuery and parks rejected payloads in a GCS
quarantine; it serves only `/healthz` and `/readyz`. The repo is a starter and a playground
for running the same images on docker-compose, k3s, Cloud Run, GKE and AWS, driven from the
`Makefile` with Terraform underneath.

This is a **Go project**. The Spring Boot / Java rules in the global `~/.claude/CLAUDE.md`
do not apply here.

## Where to look

| Read | When |
| --- | --- |
| `make` (prints every target), `Makefile`, `make/*.mk` | Before running or inventing a command: almost everything has a target |
| `README.md` | Endpoints, the full env var table, Docker, migration and release usage |
| `docs/application.md` | Changing behaviour: package layout, request flow, startup, the ingest decision, the reading model, CI |
| `docs/gcp-infrastructure.md` | k3s, Flux, identities, bring-up, operations, teardown |
| `deploy/README.md` | Cloud SQL, Cloud Run, GKE and AWS walkthrough, Phase 4 (ingest), teardown, "Gotchas, collected" |
| `deploy/terraform/README.md`, `gcp/README.md`, `aws/README.md` there | The Terraform contract, toggle files, imports, troubleshooting |
| `.claude/skills/rest-endpoint/` | Adding or changing an endpoint or a whole resource |

## Facts the code does not state

- Git: `github.com/pytsekas/experiment-go` (public). Changes land on `main` through
  squash-merged pull requests; a ruleset on every branch forbids branch deletion and
  force-pushes. Flux pushes image-tag bumps straight to `main` as `fluxcdbot` with
  `[skip ci]`, so `git fetch` before branching.
- GCP project `mikroteenus`, region `europe-north1`, zone `europe-north1-b`. AWS has no
  credentials on this machine and has never been applied.
- `cloud.google.com/go/pubsub/v2` stays on v2.7: v2.8+ needs Go 1.26 and `go.mod` is on 1.25.
- `k6` and the `aws` CLI are not installed locally.
- Start the stack through `make`: it exports the DB credentials (from `.env`, else its own
  fallbacks) to compose, whose built-in defaults differ.
- A local hook blocks shell commands whose text mentions `.env`, `PASSWORD`, `SECRET`,
  `TOKEN` and similar. Read env var names from `internal/config/config.go` or `README.md`.

## Invariants

- `cmd/api` links no `cloud.google.com`, `google.golang.org/grpc` or `google.golang.org/api`
  package. `make check-api-deps` (part of `make check` and CI) enforces it, so keep cloud
  clients out of anything `cmd/api` imports.
- `/healthz` never touches the database. `/readyz` is the probe that pings.
- Layering is handler → `Service` → `Repository`: HTTP mapping in the handler, business
  rules in the service, SQL in the repository. A new resource copies the `internal/task`
  shape (model, `Service` interface, `Repository` interface, Postgres impl), adds a handler
  file in `internal/httpapi` and registers its routes in `router.go`.
- Schema changes are migration pairs: `make migrate-new name=x`, write both `up` and `down`,
  keep the six-digit numbering. `internal/migrator/migrator_test.go` fails when a version
  lacks either file.
- A new setting goes into `config.Load` with a default (and `validate` when needed), then
  into `README.md` and `.env.example`, and, when a deployment has to set it, into
  `deploy/k8s/base/configmap.yaml` and the `app_env` maps in
  `deploy/terraform/{gcp,aws}/locals.tf`.
- Docs move with the change: the README tables (endpoints, configuration, make targets),
  the endpoint table below, `docs/application.md` and `docs/gcp-infrastructure.md`. A new
  kind of GCP resource gets a section in `deploy/scripts/gcp-resources.sh`.
- Leave alone: `deploy/flux/clusters/k3s/flux-system/` (generated), the image tags in
  `deploy/k8s/overlays/k3s/` (Flux rewrites them, and Flux applies that overlay, not
  `make`), and `_to_delete/` (old scaffold).
- Never print or commit `.env`, and never commit `terraform.tfstate*`, `*.auto.tfvars` or
  `terraform.tfvars` under `deploy/terraform/{gcp,aws}/`: they hold credentials. Toggle
  files hold only toggles (`create_*`, `image`); Terraform generates passwords into Secret
  Manager / Secrets Manager.

## Endpoints

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/healthz` | Liveness. Returns `{"status":"ok","version":...}`. |
| GET | `/readyz` | Readiness. Pings Postgres with a 2s timeout, 503 when down. |
| GET | `/api/v1/tasks?limit=20&offset=0` | `limit` 1..100, `offset` >= 0. Newest first. |
| POST | `/api/v1/tasks` | Body `{"title": "..."}`, title 1..200 chars. 201 with `Location` header. |
| GET / PUT / DELETE | `/api/v1/tasks/:id` | `id` must be a positive integer. PUT body `{"title","done"}`. DELETE returns 204. |
| GET | `/api/v1/burn?ms=N` | CPU sink for autoscaling tests, capped at 2s. Only when `ENABLE_BURN_ENDPOINT=true`. |

Success is `{"data": ...}`, errors are `{"error": "..."}`. Every response carries
`X-Request-ID` (echoed or generated), and the request log line has the same ID. Unknown
routes return 404 JSON, wrong methods 405 JSON.

## Ingest

- A new document format is one file in `internal/consumption/xmlfmt` implementing
  `consumption.Parser` with a `Register` method, plus one registration line in
  `cmd/ingest/main.go`. The registry dispatches on root element plus namespace. Normalise
  onto `consumption.Reading` as it stands; do not widen it for a single format.
- `Direction` (consumption/production) and `Measure` (gross/net) are both in the
  `readings_current` dedup key, so a new combination needs no view change.
- A new column changes `bqsink.TableSchema` and the Terraform `warehouse` module schema
  together; `go test -tags integration ./internal/consumption/bqsink/` proves they agree
  (it needs `BQ_PROJECT` and `BQ_DATASET` set to a writable dataset and skips otherwise).
  Deploy schema first: `terraform apply`, then the image. The reverse order quarantines and
  acks every message until the column exists, because a descriptor mismatch is
  `InvalidArgument`, which `classify` treats as permanent (`deploy/README.md` Phase 4).
- Carry the quantities a document states. Energy-account `netIn`/`netOut` are not
  `max(in-out,0)`: real documents report `out=201.367` with `netOut=71.917`. An absent
  quantity emits no row.

## Testing

- `make check` (fmt-check, vet, lint, check-api-deps, test) is what CI runs and must pass
  before work is called done. `make test-race` adds the race detector.
- The default test run needs no database and no cloud account. Handlers run against a `stubService`, the
  service against a `stubRepo`, and both stubs fail the test on any method the test did not
  configure, so a request that should be rejected early cannot pass by accident. Keep that
  property.
- Style: table-driven, `t.Parallel()`, `httptest.NewRecorder`, `gin.SetMode(gin.TestMode)`
  in `TestMain`, `t.Setenv` for config, `io.Discard` loggers.
- Repository SQL has no automated test. Verify it with `make up` and `make smoke`, or
  `make psql`, and say so in your report.

## Code conventions

- Errors: wrap with `fmt.Errorf("context: %w", err)`, compare with `errors.Is`, define
  package-level sentinels (`ErrNotFound`, `ErrInvalidTitle`). The repository maps
  `pgx.ErrNoRows` to `ErrNotFound`; handlers map sentinels to 404/400 and everything else to
  a logged 500. A blank line precedes an early `return`.
- Logging: `slog` with key/value attrs (`slog.String`, `slog.Int64`, ...). DSNs, passwords
  and request bodies stay out of logs. The middleware logs each request once; handlers log
  only unexpected errors.
- Interfaces are satisfied explicitly: `var _ Service = (*service)(nil)`.
- Constructors accept a `*slog.Logger` and fall back to `slog.Default()` when nil.
- Validation has three layers: Gin binding tags for transport
  (`binding:"required,min=1,max=200"`), the service for the domain, a matching DB `CHECK`
  as last resort.
- `int32` conversions from config carry `//nolint:gosec` with a reason.

## Cloud

- Confirm with the user before running any `make sql-*`, `gke-*`, `k3s-*` (incl.
  `k3s-teardown`), `ingest-deploy`, `ingest-destroy`, `run-deploy`, `k8s-*`, `teardown-*` or
  `aws-*` (all `aws-*` except `aws-config` and `aws-tf-plan`): they create billable
  resources or destroy data. `make gcp-resources PROJECT_ID=mikroteenus` is read-only, free
  and needs no confirmation; it shows what really exists.
- State on 2026-12-24: only the base layer (enabled APIs, Artifact Registry) is applied.
  The k3s and ingest layers were torn down after 2026-12-15, so
  `docs/gcp-infrastructure.md` describes a setup that is not running. Cloud SQL, GKE and
  the Terraform-managed Cloud Run are off.
- A Cloud Run service `experiment-go` (created 2026-08-30, scaled to zero) exists outside
  Terraform's state, so `make run-deploy` fails with "already exists" until it is deleted
  or imported.
- Cloud images are built with `make image-push` (buildx `linux/amd64`). A plain
  `docker build` on Apple Silicon produces arm64 images that crash with `exec format error`.
- Terraform changes go into the module that owns the resource; the roots only wire modules.
  Variable and output names are identical in `gcp/` and `aws/` apart from the GCP-only and
  AWS-only lists in `deploy/terraform/README.md`. Check with
  `diff <(grep '^variable' deploy/terraform/gcp/variables.tf | sort) <(grep '^variable' deploy/terraform/aws/variables.tf | sort)`.
- The k8s base sets no CPU limit on the API container by design, so latency measurements
  are not throttled. Do not add one.
