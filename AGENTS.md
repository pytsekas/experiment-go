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
| `README.md` | The full env var table, Docker, migration and release usage |
| `docs/api.md` | The HTTP surface: every endpoint, bodies, status codes, error messages, the response envelope |
| `docs/application.md` | Changing behaviour: package layout, request flow, startup, the ingest decision, the reading model, CI |
| `docs/infrastructure.md` | Any cloud, Terraform, k8s or Flux work: what is deployed now, the rules for changing it, the commands, and which deeper document (`docs/gcp-infrastructure.md`, `deploy/README.md`, the Terraform READMEs) covers what |
| `.claude/skills/rest-endpoint/` | Adding or changing an endpoint or a whole resource. `.agents/skills/rest-endpoint/` is an identical copy: edit both together |

## Facts the code does not state

- Git: `github.com/pytsekas/experiment-go` (public). Changes land on `main` through
  squash-merged pull requests; a ruleset on every branch forbids branch deletion and
  force-pushes. Flux pushes image-tag bumps straight to `main` as `fluxcdbot` with
  `[skip ci]`, so `git fetch` before branching.
- GCP project `mikroteenus`, region `europe-north1`, zone `europe-north1-b`. AWS has no
  credentials on this machine.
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
- Docs move with the change: the endpoint and error tables in `docs/api.md`, the README
  tables (configuration, make targets), `docs/application.md`, `docs/infrastructure.md` and
  `docs/gcp-infrastructure.md`.
- Leave `_to_delete/` alone: it is an old scaffold.
- Never print or commit `.env`, and never commit `terraform.tfstate*`, `*.auto.tfvars` or
  `terraform.tfvars` under `deploy/terraform/{gcp,aws}/`: they hold credentials.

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
- The default test run needs no database and no cloud account. Handlers run against a
  `stubService`, the service against a `stubRepo`, and both stubs fail the test on any
  method the test did not configure, so a request that should be rejected early cannot pass
  by accident. Keep that property.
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
- Read `docs/infrastructure.md` before any cloud, Terraform, k8s or Flux change. It holds
  the current deployment state and the rules for changing infrastructure.
- Three of those rules hold even before you open it: build cloud images with
  `make image-push` (buildx `linux/amd64`; a plain `docker build` on Apple Silicon gives
  arm64); leave `deploy/flux/clusters/k3s/flux-system/` and the image tags in
  `deploy/k8s/overlays/k3s/` to Flux; add no CPU limit to the API container in
  `deploy/k8s/base`.
