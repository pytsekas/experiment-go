# Self-managed k3s on GCP, deployed from GitHub — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship the API as a ~17 MB `scratch` image and ingest as a separate pull-based
worker, built by GitHub on every push to `main` and rolled out by Flux onto a single-VM
k3s cluster in GCP that survives VM replacement with its data.

**Architecture:** Two binaries from one module (`cmd/api`, `cmd/ingest`); the API's
import graph never reaches Google Cloud libraries, enforced by a CI guard. Terraform
creates one Compute Engine VM with a separate data disk and a Secret Manager password;
a startup script installs k3s. Flux in the cluster watches GHCR and the repo, commits
tag bumps to `main` with `[skip ci]`, and applies postgres → migrate Job → apps.

**Tech Stack:** Go 1.25, Gin, pgx v5, golang-migrate, `cloud.google.com/go/pubsub/v2`,
Docker buildx, GitHub Actions, GHCR, Terraform (google ~> 6.0), k3s, Traefik, Flux v2
(with image-reflector and image-automation controllers), Kustomize.

**Spec:** `docs/superpowers/specs/2026-12-11-k3s-gcp-deploy-design.md` (approved
2026-12-11). Read it before any task; this plan argues from it.

## Global Constraints

- Project `mikroteenus`, region `europe-north1`, zone `europe-north1-b`.
- Repo `github.com/pytsekas/experiment-go` is **public**: no credential, password or
  kubeconfig ever enters git, tfvars, CI logs or app logs.
- A local hook blocks shell commands whose text contains `.env`, `PASSWORD`, `SECRET`,
  `TOKEN` and similar. Write such files with the editor tools; split grep patterns.
- `make check` (fmt-check, vet, lint, test) passes at the end of every task that touches Go.
- Repo test style: table-driven, `t.Parallel()`, stubs that fail the test on any
  unconfigured method, `io.Discard` loggers, `t.Setenv` for config.
- Images: `ghcr.io/pytsekas/experiment-go` (api), `ghcr.io/pytsekas/experiment-go-ingest`.
  Main-branch tags `main-<run_number>-<short_sha>`; Flux policy regex
  `^main-(?P<n>[0-9]+)-[0-9a-f]+$`, numerical ascending on `n`.
- API image ≤ 20 MB. `go list -deps ./cmd/api` contains no `cloud.google.com/...`,
  `google.golang.org/grpc`, `google.golang.org/api` package.
- Firewall: never 22 or 6443 from `0.0.0.0/0`; SSH only from `35.235.240.0/20`.
- Anything that creates or destroys billable GCP resources (`terraform apply`, `make
  k3s-*` that applies, data-disk deletion) needs the owner's explicit OK at that moment.
- Git: branch from `origin/main` with `git switch --no-track -c <branch> origin/main`;
  one PR per group below; commit messages end with
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Never edit `_to_delete/`. Never commit `.env`, `*.tfstate*`, `*.auto.tfvars`, `terraform.tfvars`.

## Review Focus

1. **SIGTERM mid-message.** Cancelling the receive context makes the parser return
   `context.Canceled`, which is not `ErrTransient`; without care the message would be
   quarantined and acked, i.e. silently dropped. Expected: nack. Test in Task 2.
2. **Empty or non-XML payload.** Expected: quarantined under its message ID and acked,
   never retried forever. Test in Task 2.
3. **VM reboot (not replacement).** The startup script runs again on every boot.
   Expected: no reformat of the data disk, same password, pods back. Step in Task 10.
4. **k3s starting before the data disk is mounted.** Postgres would write into the boot
   disk under the same path and the data would vanish on replacement. Expected: k3s
   install/start waits for the mount; checked in Task 10 with `findmnt`.
5. **Flux tag-bump commit.** Expected: no publish run starts for it. Checked in Task 10.

---

## PR 0 — green `main`

### Task 0: Land the energy-account parser as it is

**Files:**
- Add (untracked today): `internal/consumption/xmlfmt/energyaccount.go`,
  `internal/consumption/xmlfmt/xmlfmt.go`, `energyaccount_test.go`,
  `energyaccount_malformed_test.go`, `helpers_test.go`, `testdata/energyaccount-valid.xml`
- Not added: `energy_account_market_document-full.xml` (repo root; no Go file references
  it), `.agents/`, `.claude/worktrees/`

- [ ] **Step 1:** `git fetch && git switch --no-track -c fix/energy-account-parser origin/main`.
  The untracked files carry over in the working tree.
- [ ] **Step 2:** Run `make check`. Expected: PASS. If it fails, fix only what is needed
  for the existing tests and linters to pass; do not extend the parser.
- [ ] **Step 3:** Commit exactly the six files: `feat(xmlfmt): add energy-account parser`.
- [ ] **Step 4:** Push, open a PR, wait for CI. Expected: `Lint & test` and
  `Docker image` green. Squash-merge, then clean up per the global git rules.

---

## PR 1 — two binaries, ingest pulls

Branch: `feature/split-ingest-pull`. First commit: the spec and this plan.

### Task 1: Config knows its role

**Files:**
- Modify: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  ```go
  type Role int
  const (
      RoleAPI Role = iota
      RoleIngest
  )
  func Load(role Role) (Config, error)
  type Ingest struct {
      Subscription     string // PUBSUB_SUBSCRIPTION, required for RoleIngest
      MaxOutstanding   int    // INGEST_MAX_OUTSTANDING, default 1, must be >= 1
      BQProject        string // BQ_PROJECT, "" = runtime project
      BQDataset        string // BQ_DATASET, required for RoleIngest
      BQTable          string // BQ_TABLE, default "readings"
      QuarantineBucket string // QUARANTINE_BUCKET, required for RoleIngest
      BatchRows        int    // INGEST_BATCH_ROWS, default 5000, must be >= 1
  }
  ```
  Removed: `Ingest.Enabled`, `Audience`, `PushServiceAccount` and the env vars
  `ENABLE_INGEST_ENDPOINT`, `PUBSUB_AUDIENCE`, `PUBSUB_PUSH_SERVICE_ACCOUNT`.

- [ ] **Step 1: Rewrite the ingest tests**

  Replace `TestLoadIngestDefaultsOff`, `TestLoadIngestRequiresItsSettings`,
  `TestLoadIngestMakesDatabaseOptional`, `TestLoadDatabaseStillRequiredWithoutIngest` with:
  - `TestLoadAPIRequiresDatabase`: no DSN, `Load(RoleAPI)` → error mentioning `DATABASE_URL`.
  - `TestLoadAPIIgnoresIngestSettings`: DSN set, no ingest vars → no error.
  - `TestLoadIngestWithoutDatabase`: no DSN, all ingest vars set → no error;
    `BQTable == "readings"`, `BatchRows == 5000`, `MaxOutstanding == 1`.
  - `TestLoadIngestRequiresItsSettings` (table): each of `PUBSUB_SUBSCRIPTION`,
    `BQ_DATASET`, `QUARANTINE_BUCKET` blanked in turn → error naming that variable.
  - `TestLoadIngestRejectsNonPositive` (table): `INGEST_BATCH_ROWS=0`,
    `INGEST_MAX_OUTSTANDING=0` → error.
  Update every other `Load()` call in the file to `Load(RoleAPI)`.

- [ ] **Step 2:** `go test ./internal/config/...` → FAIL (does not compile: `Load` takes no argument).
- [ ] **Step 3:** Implement `Load(role)`; `validate` requires the DSN only for `RoleAPI`
  and runs `Ingest.validate` only for `RoleIngest`. Error text:
  `config: %s must be set for the ingest role`.
- [ ] **Step 4:** `go test ./internal/config/...` → PASS. (`cmd/api` will not compile
  until Task 3; that is expected within this PR.)
- [ ] **Step 5:** Commit `feat(config): select validation by role, pull-ingest settings`.

### Task 2: Pull handler with the ack/nack decision table

**Files:**
- Create: `internal/consumption/pull/handler.go`, `internal/consumption/pull/subscriber.go`
- Test: `internal/consumption/pull/handler_test.go`
- Modify: `go.mod`, `go.sum` (add `cloud.google.com/go/pubsub/v2`)

**Interfaces:**
- Consumes: `consumption.Message{ID, Payload, Attributes}`, `consumption.ErrTransient`.
- Produces:
  ```go
  type Ingester interface {
      Ingest(ctx context.Context, msg consumption.Message) (int, error)
  }
  type Quarantiner interface {
      Quarantine(ctx context.Context, messageID string, payload []byte, reason string) error
  }
  type Decision int
  const (
      Ack Decision = iota
      Nack
  )
  func NewHandler(svc Ingester, q Quarantiner, log *slog.Logger) *Handler // nil log → slog.Default()
  func (h *Handler) Handle(ctx context.Context, msg consumption.Message) Decision
  // Run blocks until ctx is cancelled; returns nil on cancellation.
  // markReady is called once the receive loop has started.
  func Run(ctx context.Context, sub *pubsub.Subscriber, h *Handler, markReady func()) error
  ```
  `*quarantine.GCS` and `*consumption.Service` satisfy the two interfaces unchanged.

- [ ] **Step 1: Write `TestHandle` (table-driven) with failing stubs**

  `stubIngester` and `stubQuarantiner` call `t.Fatalf` when invoked without a configured func.

  | case | Ingest returns | Quarantine | want | quarantine called with |
  | --- | --- | --- | --- | --- |
  | stored | `(12, nil)` | not configured | `Ack` | — |
  | transient | `(0, fmt.Errorf("bq: %w", consumption.ErrTransient))` | not configured | `Nack` | — |
  | permanent | `(0, errors.New("no parser for root"))` | returns nil | `Ack` | id `"m-1"`, payload as sent, reason contains `"no parser for root"` |
  | quarantine fails | `(0, errors.New("bad"))` | returns `errors.New("gcs down")` | `Ack` | id `"m-1"` |
  | ctx cancelled | `(0, context.Canceled)` with the handler's ctx already cancelled | not configured | `Nack` | — |
  | deadline | `(0, fmt.Errorf("parse: %w", context.DeadlineExceeded))` | not configured | `Nack` | — |
  | empty payload | `(0, errors.New("EOF"))`, msg `Payload: nil` | returns nil | `Ack` | id `"m-1"`, payload `nil` |

- [ ] **Step 2:** `go test ./internal/consumption/pull/...` → FAIL (package missing).
- [ ] **Step 3: Implement `Handle`.** Order of checks: nil error → Ack;
  `errors.Is(err, consumption.ErrTransient)` or `errors.Is(err, context.Canceled)` or
  `errors.Is(err, context.DeadlineExceeded)` or `ctx.Err() != nil` → Nack; otherwise
  quarantine then Ack. Log lines and attributes copy the push handler's
  (`internal/httpapi/ingest.go`): `message_id`, `bytes`, `readings`, `duration_ms`,
  `outcome` = `stored` | `retry` | `quarantined`. Quarantine with a context that is not
  the (possibly cancelled) receive context: `context.WithoutCancel(ctx)` plus a 30 s timeout.
- [ ] **Step 4:** `go test ./internal/consumption/pull/...` → PASS.
- [ ] **Step 5: Implement `Run`** in `subscriber.go` on the v2 client (confirm the API in
  current docs first: `pubsub.NewClient`, `client.Subscriber(name)`,
  `sub.ReceiveSettings`). Set `NumGoroutines = 1` and `MaxOutstandingMessages` from the
  caller (the subscriber is built in `cmd/ingest`; `Run` only receives). Map
  `m.ID`, `m.Data`, `m.Attributes` to `consumption.Message`; `Ack` → `m.Ack()`,
  `Nack` → `m.Nack()`. Return nil when the error is `context.Canceled`. No unit test:
  it is a thin adapter, covered by the live check in Task 10.
- [ ] **Step 6:** `go mod tidy && go build ./internal/consumption/pull/...` → OK.
- [ ] **Step 7:** Commit `feat(ingest): pull handler with ack/nack decision table`.

### Task 3: `cmd/ingest`, a lean `cmd/api`, and the dependency guard

**Files:**
- Create: `cmd/ingest/main.go`
- Modify: `cmd/api/main.go`, `cmd/api/migrate.go` (only if it calls `config.Load`),
  `internal/httpapi/router.go`, `internal/httpapi/router_test.go`, `Makefile`,
  `.github/workflows/ci.yml`, `.env.example`, `README.md`, `AGENTS.md`
- Delete: `internal/httpapi/ingest.go`, `ingest_test.go`, `oidc.go`, `oidc_test.go`

**Interfaces:**
- Consumes: `config.Load(config.RoleIngest)`, `pull.NewHandler`, `pull.Run`,
  `bqsink.New`, `quarantine.NewGCS`, `xmlfmt.NewESMP`, `xmlfmt.NewEnergyAccount`,
  `httpapi.NewRouter`, `httpapi.NewServer`, `httpapi.Pinger`.
- Produces: `httpapi.Deps` without `EnableIngest`, `Ingest`, `Verifier`, `Quarantine`;
  binaries `bin/api` and `bin/ingest`; make target `check-api-deps`.

- [ ] **Step 1: Write the guard first.** Makefile target `check-api-deps` that fails
  when `go list -deps ./cmd/api | grep -E '^(cloud\.google\.com|google\.golang\.org/(grpc|api))'`
  prints anything; add it to `check`. Run `make check-api-deps` → FAIL (today's API
  links 84 such packages).
- [ ] **Step 2: Strip ingest from the API.** Delete the four `httpapi` files; drop the
  ingest fields and route from `Deps`/`NewRouter`; remove `TestIngestRoleConfiguration`
  and the ingest stubs from `router_test.go` (keep the tasks-absent and burn tests).
  `cmd/api/main.go`: `config.Load(config.RoleAPI)`, delete `wireIngest` and the
  `cfg.Ingest` branch; the pool is always opened. Update the package comment.
- [ ] **Step 3:** `make check-api-deps` → PASS. `go test ./internal/httpapi/...` → PASS.
- [ ] **Step 4: Write `cmd/ingest/main.go`.** `config.Load(config.RoleIngest)`, same
  logger setup with `service=experiment-go-ingest`, signal context. Build sink,
  quarantine (close both on exit, as `wireIngest` did), registry with both parsers,
  `consumption.NewService`, `pull.NewHandler`. Subscriber from
  `pubsub.NewClient(ctx, pubsub.DetectProjectID)` and `cfg.Ingest.Subscription`, with
  `MaxOutstandingMessages = cfg.Ingest.MaxOutstanding`. Health: `httpapi.NewRouter(Deps{
  Logger, Version, Prodlike, DB: ready})` where `ready` is a `Pinger` whose `Ping`
  returns an error until `markReady` has been called (an `atomic.Bool`). Run the HTTP
  server and `pull.Run` together; when either returns, cancel the other and return the
  first non-cancellation error. `var version = "dev"`, injected via `-X main.version`.
- [ ] **Step 5: Makefile.** `build` builds both: `bin/api` from `./cmd/api`,
  `bin/ingest` from `./cmd/ingest`, same `LDFLAGS`. `run` unchanged (API).
- [ ] **Step 6: CI.** In `ci.yml`'s test job add `- name: API links no cloud libraries`
  `run: make check-api-deps` after Vet.
- [ ] **Step 7: Docs.** `.env.example` and README config table: remove the three push
  variables, add `PUBSUB_SUBSCRIPTION`, `INGEST_MAX_OUTSTANDING`. README and AGENTS.md:
  two binaries, the guard, ingest pulls. AGENTS.md "Testing requirements" gains
  `consumption/pull` in the package list.
- [ ] **Step 8:** `make check && make build && ls -lh bin/` → PASS; `bin/api` ≤ 20 MB.
  `make up && make smoke` → PASS (the Dockerfile still builds `./cmd/api`, unchanged in this PR).
- [ ] **Step 9:** Commit `feat: split ingest into its own binary, keep the API free of cloud libraries`.

### Task 4: Terraform: ingest from push to pull, Cloud Run ingest removed

**Files:**
- Modify: `deploy/terraform/gcp/modules/messaging/{main,variables,outputs}.tf`,
  `deploy/terraform/gcp/{main,locals,variables,outputs}.tf`, `make/gcp.mk`,
  `deploy/README.md`, `deploy/terraform/gcp/README.md`, `AGENTS.md`

**Interfaces:**
- Produces: `module.messaging[0].subscription` (the pull subscription's name), gated on
  `create_ingest` alone; root output `ingest_subscription` likewise. Task 7 grants the
  VM `roles/pubsub.subscriber` on it.

- [ ] **Step 1:** Messaging module: delete `push_config`, the `push_token_creator`
  binding, variables `push_endpoint`, `push_service_account`, `audience` and
  `project_id` if it becomes unused. Keep everything else. Output description →
  "Pull subscription the ingest worker reads".
- [ ] **Step 2:** Root: delete `module.ingest_service`, `google_service_account.pubsub_push`,
  `google_cloud_run_v2_service_iam_member.push_invoker`, `local.ingest_env`, output
  `ingest_url`, variables `ingest_audience`, `ingest_cpu`, `ingest_memory`. `module.messaging`
  count becomes `var.create_ingest ? 1 : 0`, no `depends_on` on the service. Grant
  `google_service_account.ingest` `roles/pubsub.subscriber` on the subscription (used
  when ingest runs anywhere with that identity).
- [ ] **Step 3:** `make/gcp.mk`: `ingest-deploy` no longer needs `image-push`; update its
  help text and the teardown note at line ~149–160 to match what is now gated on what.
- [ ] **Step 4:** `terraform -chdir=deploy/terraform/gcp fmt -check && terraform -chdir=deploy/terraform/gcp validate` → OK.
  `make tf-plan` → the plan touches no live resource (nothing ingest-related is applied;
  base layer unchanged). Parity diff (AGENTS.md command) now lists only
  `create_ingest`, `ingest_create_topic`, `ingest_topic`, `ingest_topic_project`,
  `project_id`, `registry_repo`, `zone` vs `vpc_cidr`; update the exception list in
  AGENTS.md and `deploy/terraform/README.md` to exactly that.
- [ ] **Step 5:** `deploy/README.md` Phase 4 (ingest): replace the push/Cloud Run text
  with "ingest runs in k3s and pulls; see the k3s phase" (the phase itself lands in Task 11).
- [ ] **Step 6:** Commit `feat(terraform): pull subscription for ingest, drop Cloud Run ingest`.
  Open PR 1, review, CI green, squash-merge, clean up.

---

## PR 2 — small images, published from GitHub

Branch: `feature/small-images-ci-publish`.

### Task 5: Two image targets

**Files:**
- Modify: `Dockerfile`, `docker-compose.yml`, `Makefile`, `.dockerignore` (if needed), `README.md`

**Interfaces:**
- Produces: `docker build --target api` and `--target ingest`; build arg `VERSION`.
  Both final images run as uid 10001 and use `ENTRYPOINT ["/<binary>"]`.

- [ ] **Step 1:** Builder stage builds `/out/api` and `/out/ingest` with the existing
  flags; also writes `/out/passwd` containing `app:x:10001:10001::/:/sbin/nologin`.
- [ ] **Step 2:** `FROM scratch AS api`: copy `/etc/ssl/certs/ca-certificates.crt` from
  the builder, `/out/passwd` → `/etc/passwd`, `/out/api` → `/api`; `USER 10001:10001`;
  same `ENV` block and `EXPOSE 8080`; no `HEALTHCHECK`.
  `FROM gcr.io/distroless/static-debian12:nonroot AS ingest`: `/out/ingest` → `/ingest`;
  `ENV APP_ENV=production LOG_FORMAT=json HTTP_PORT=8080`.
  `api` is the **last** stage so a plain `docker build` (compose, `make docker-build`)
  still produces the API.
- [ ] **Step 3:** `docker-compose.yml` api service: `build.target: api`. Makefile:
  `docker-build` builds both (`$(DOCKER_IMAGE):$(DOCKER_TAG)` and
  `$(DOCKER_IMAGE)-ingest:$(DOCKER_TAG)`); `sh` target prints that the api image has no
  shell; `image-push` pushes the api target (unchanged behaviour for GKE/Cloud Run).
- [ ] **Step 4:** `make docker-build && docker image ls experiment-go` → api ≤ 20 MB.
  `docker run --rm experiment-go:<tag>` exits non-zero with `fatal: config: DATABASE_URL`;
  `docker run --rm experiment-go-ingest:<tag>` exits non-zero with `PUBSUB_SUBSCRIPTION`.
  `make up && make smoke` → PASS.
- [ ] **Step 5:** README Docker section: two targets, sizes, no shell in the api image.
  Commit `feat(docker): scratch api image and distroless ingest image`.

### Task 6: Publish on push to `main`; releases publish both images

**Files:**
- Create: `.github/workflows/publish.yml`
- Modify: `.github/workflows/ci.yml` (docker job), `.github/workflows/release.yml`

**Interfaces:**
- Produces: on each qualifying push to `main`, `ghcr.io/pytsekas/experiment-go:main-<run_number>-<sha7>`
  and `ghcr.io/pytsekas/experiment-go-ingest:<same tag>`, `linux/amd64`, `VERSION` = the tag.

- [ ] **Step 1:** `publish.yml`: `on: push: branches: [main], paths-ignore: ['deploy/**', 'docs/**', '**.md']`.
  Add `workflow_call:` to `ci.yml`'s triggers; `publish.yml`'s job `test` is
  `uses: ./.github/workflows/ci.yml`, so the checks live in one place. Job `publish` `needs: test`, `permissions: { contents: read, packages: write }`,
  logs in to GHCR with `GITHUB_TOKEN`, builds both targets with
  `docker/build-push-action`, `platforms: linux/amd64`, gha cache, pushes.
- [ ] **Step 2:** `ci.yml` docker job: build both targets with `load: true` and run both
  smoke checks from Task 5 Step 4. Keep `on: push: [main]` + `pull_request` as today.
- [ ] **Step 3:** `release.yml` image job: publish both images (matrix over target),
  multi-arch as today, tags unchanged in form.
- [ ] **Step 4:** Validate syntax: `actionlint` if installed, otherwise push the branch
  and confirm the PR's CI run shows both docker smoke steps green.
- [ ] **Step 5:** Commit `ci: publish api and ingest images to GHCR on main`. Open PR 2,
  review, merge. After the merge, confirm the publish run pushed both tags
  (`gh run list --workflow publish.yml`).
- [ ] **Step 6 (owner, manual):** set both GHCR packages to **public**
  (github.com/users/pytsekas/packages → package → settings). Verify:
  `docker pull ghcr.io/pytsekas/experiment-go:<tag>` works logged out.

---

## PR 3 — the k3s cluster

Branch: `feature/k3s-gcp`.

### Task 7: Terraform module `k3s`

**Files:**
- Create: `deploy/terraform/gcp/modules/k3s/{main,variables,outputs}.tf`,
  `deploy/terraform/gcp/modules/k3s/startup.sh.tftpl`
- Modify: `deploy/terraform/gcp/{main,variables,outputs}.tf`, `versions.tf` (add the
  `random` provider if absent), `deploy/terraform/README.md`, `AGENTS.md`

**Interfaces:**
- Consumes: `google_service_account.ingest`, `module.messaging[0].subscription`,
  `module.warehouse` writer grant, quarantine bucket (all only when `create_ingest`).
- Produces: root variables `create_k3s_data` (bool, default false: data disk, password,
  VM service account), `create_k3s` (bool, default false: VM, static IP, firewall;
  a `precondition` requires `create_k3s_data`), `k3s_machine_type` (default
  `e2-medium`), `k3s_spot` (default false), `k3s_version` (pinned string, the current
  stable `v1.xx.y+k3s1`), `k3s_data_disk_gb` (default 20). Module instantiated as
  `module "k3s"` with `count = var.create_k3s_data ? 1 : 0` and input `create_vm =
  var.create_k3s`; VM, IP and firewall inside it use `count = var.create_vm ? 1 : 0`.
  Instance resource name `this` → address `module.k3s[0].google_compute_instance.this[0]`.
  Outputs `k3s_ip`, `k3s_vm`, `k3s_zone`, `k3s_vm_service_account`,
  `k3s_db_password_secret` (the Secret Manager id, never the value).

- [ ] **Step 1: Module resources.** Data layer (always, when the module exists):
  `google_compute_disk` data disk, `pd-balanced`; `google_service_account` for the VM;
  `random_password` (32 chars, no special chars) → `google_secret_manager_secret` +
  version; `secretAccessor` on that one secret for the VM SA. VM layer (`create_vm`):
  `google_compute_address` (static IP); `google_compute_instance.this` (Debian 12, boot
  disk 20 GB, data disk attached with `device_name = "k3s-data"`, `scheduling` per
  `k3s_spot`, the VM SA with scope `cloud-platform`, metadata `startup-script` from the
  template); firewall rules `tcp:80` from `0.0.0.0/0`, `tcp:22` and `tcp:6443` from
  `35.235.240.0/20` only, all targeting a network tag on the VM. No `prevent_destroy`:
  the separate toggle is what protects the disk.
- [ ] **Step 2: Startup script** (`startup.sh.tftpl`, `set -euo pipefail`, idempotent):
  1. If `/dev/disk/by-id/google-k3s-data` has no filesystem (`blkid` empty) → `mkfs.ext4`; never otherwise.
  2. Mount at `/mnt/data` via an `/etc/fstab` entry by UUID (added once); `mount -a`;
     `mkdir -p /mnt/data/postgres`; abort if `findmnt /mnt/data` fails.
  3. Install k3s only if `k3s` is absent: `INSTALL_K3S_VERSION=${k3s_version}`,
     `--tls-san ${static_ip}`, `--write-kubeconfig-mode 600`. Add a systemd drop-in
     `RequiresMountsFor=/mnt/data` for `k3s.service` before first start.
  4. Wait for the node to be Ready; fetch the password from Secret Manager with the
     metadata-server token (`curl` to the Secret Manager REST `:access` endpoint; no
     gcloud dependency), then `kubectl create namespace experiment-go --dry-run=client -o yaml | kubectl apply -f -`
     and `kubectl -n experiment-go create secret generic experiment-go-db --from-literal=password=... --dry-run=client -o yaml | kubectl apply -f -`.
     Never echo the value; run that block with `set +x`.
- [ ] **Step 3: Root wiring.** When `create_k3s_data && create_ingest`, grant
  `module.k3s[0].vm_service_account` in the root (no change to the warehouse module):
  `google_bigquery_dataset_iam_member` on `module.warehouse[0].dataset_id` with the same
  role the warehouse module grants its writer, `roles/storage.objectCreator` on the
  quarantine bucket, `roles/pubsub.subscriber` on `module.messaging[0].subscription`.
  `create_k3s_data` with `create_ingest = false` must plan cleanly.
- [ ] **Step 4:** Parity: add the six `create_k3s*`/`k3s_*` variables to the documented
  GCP-only exception list (AGENTS.md, `deploy/terraform/README.md`).
- [ ] **Step 5:** `terraform fmt -check`, `terraform validate` → OK.
  `terraform plan -var create_k3s_data=true -var create_k3s=true` (no apply) → creates
  address, disk, instance, SA, firewall ×3, password, secret, version, IAM; destroys
  nothing. Add `-var create_ingest=true` → plus the three ingest grants.
  `-var create_k3s=true` alone → fails on the precondition with a clear message.
- [ ] **Step 6:** Commit `feat(terraform): k3s host on Compute Engine with a persistent data disk`.

### Task 8: Make targets for the k3s host

**Files:**
- Modify: `make/gcp.mk`, `README.md` (make target table)

**Interfaces:**
- Produces (exact names): `k3s-create`, `k3s-destroy`, `k3s-replace`, `k3s-tunnel`,
  `k3s-kubeconfig`, `k3s-flux-bootstrap`, `k3s-smoke`, `k3s-data-destroy`, `k3s-ip`.

- [ ] **Step 1:** Two toggle files, matching `gke-create`'s apply wrapper.
  `k3s-create`: writes `create_k3s_data = true` to `$(TF_DIR)/k3s-data.auto.tfvars` and
  `create_k3s = true` to `$(TF_DIR)/k3s.auto.tfvars`, applies. `k3s-destroy`: removes
  only `k3s.auto.tfvars`, applies, prints "data disk and password kept". `k3s-data-destroy`:
  refuses while `k3s.auto.tfvars` exists, asks `Type DELETE to destroy the k3s data disk and password:`,
  removes `k3s-data.auto.tfvars`, applies. `k3s-replace`:
  `terraform apply -replace='module.k3s[0].google_compute_instance.this[0]'` with the wrapper's vars.
- [ ] **Step 2:** `k3s-tunnel`: `gcloud compute start-iap-tunnel $(K3S_VM) 6443 --local-host-port=localhost:16443 --zone $(ZONE)`.
  `k3s-kubeconfig`: copy `/etc/rancher/k3s/k3s.yaml` over IAP SSH, rewrite the server to
  `https://127.0.0.1:16443`, write `~/.kube/k3s-experiment-go.yaml` with mode 600,
  print the `export KUBECONFIG=...` line.
- [ ] **Step 3:** `k3s-flux-bootstrap`: `flux bootstrap github --owner=pytsekas --repository=experiment-go --branch=main --path=deploy/flux/clusters/k3s --personal --components-extra=image-reflector-controller,image-automation-controller`
  (the GitHub token comes from the environment the owner provides at run time; the
  target never prints it). `k3s-smoke`: runs `make smoke` against `http://$(K3S_IP)`
  (reuse the smoke recipe with a `BASE_URL` variable).
- [ ] **Step 4:** `make -n` each target → the commands print with the resolved vars.
  Commit `feat(make): k3s host targets`.

### Task 9: Cluster manifests and Flux layout

**Files:**
- Create: `deploy/k8s/overlays/k3s/{kustomization,postgres,ingress,configmap-patch,ingest}.yaml`,
  `deploy/k8s/overlays/k3s/migrate/kustomization.yaml`,
  `deploy/k8s/overlays/k3s/infra/kustomization.yaml`,
  `deploy/flux/clusters/k3s/{infra,migrate,apps,images}.yaml`
- Modify: none in `base/` (GKE/EKS must render unchanged)

**Interfaces:**
- Consumes: base resources, Secret `experiment-go-db` (key `password`, created by the
  startup script), images from Task 6.
- Produces: three Flux `Kustomization`s `infra` → `migrate` → `apps`; image policies
  `api` and `ingest`; image-automation markers `# {"$imagepolicy": "flux-system:api"}`
  and `# {"$imagepolicy": "flux-system:ingest"}` on the tag lines.

- [ ] **Step 1: infra** (`overlays/k3s/infra`): PV `experiment-go-postgres`
  (`local.path: /mnt/data/postgres`, `capacity: 10Gi`, `persistentVolumeReclaimPolicy: Retain`,
  `storageClassName: ""`, node affinity on `kubernetes.io/hostname` exists); PVC with
  `storageClassName: ""` and `volumeName: experiment-go-postgres`; StatefulSet
  `postgres:17-alpine`, `POSTGRES_USER=app`, `POSTGRES_DB=experiment`, password from the
  Secret, `PGDATA=/var/lib/postgresql/data/pgdata`, readiness `pg_isready`; Service
  `postgres:5432`.
- [ ] **Step 2: migrate** (`overlays/k3s/migrate`): the base `migrate-job.yaml` with
  image `ghcr.io/pytsekas/experiment-go` and the configmap patch.
- [ ] **Step 3: apps** (`overlays/k3s`): base minus `migrate-job.yaml` (use a
  `$patch: delete` or list resources explicitly), `configmap-patch.yaml`
  (`POSTGRES_HOST=postgres`, `POSTGRES_SSLMODE=disable`), `ingress.yaml` (Traefik,
  `/` → `experiment-go:80`), `ingest.yaml` (ConfigMap with `PUBSUB_SUBSCRIPTION`,
  `BQ_DATASET`, `BQ_TABLE`, `QUARANTINE_BUCKET`, `INGEST_MAX_OUTSTANDING=1`,
  `LOG_FORMAT=json`; Deployment `experiment-go-ingest`, 1 replica,
  `terminationGracePeriodSeconds: 150`, probes on `/healthz` and `/readyz`, requests
  `cpu: 100m, memory: 128Mi`, limit `memory: 512Mi`, same securityContext as base;
  HPA min 1 max 3 at 70% CPU). `images:` entries for both images with the policy markers.
  Values for the ingest ConfigMap come from `terraform output` (dataset, bucket,
  subscription); write them in, they are not credentials.
- [ ] **Step 4: Flux objects** (`deploy/flux/clusters/k3s`): `GitRepository` comes from
  bootstrap. `infra.yaml` Kustomization (path `./deploy/k8s/overlays/k3s/infra`,
  `wait: true`, `prune: true`, interval 5m); `migrate.yaml` (path `.../migrate`,
  `force: true`, `wait: true`, `dependsOn: infra`); `apps.yaml` (path
  `./deploy/k8s/overlays/k3s`, `dependsOn: migrate`). `images.yaml`: two
  `ImageRepository` (interval 1m), two `ImagePolicy` with
  `filterTags.pattern: '^main-(?P<n>[0-9]+)-[0-9a-f]+$'`, `extract: '$n'`,
  `policy.numerical.order: asc`; one `ImageUpdateAutomation` on `main`,
  `update.path: ./deploy/k8s/overlays`, `strategy: Setters`, commit author `fluxcdbot`,
  `messageTemplate` containing `[skip ci]`.
- [ ] **Step 5:** `kubectl kustomize deploy/k8s/overlays/k3s`, `.../infra`, `.../migrate`
  render without error; `kubectl kustomize deploy/k8s/overlays/gke` output is byte-identical
  to `main`'s (diff it). If `flux` is installed (`brew install fluxcd/tap/flux`),
  `flux build kustomization apps --path ./deploy/k8s/overlays/k3s --dry-run` → OK.
- [ ] **Step 6:** Commit `feat(k8s): k3s overlay and Flux layout`. Open PR 3 (Tasks 7–9),
  review, CI green, squash-merge, clean up. Flux files on `main` before a cluster exists
  are harmless, and bootstrap in Task 10 needs them there.

---

## PR 4 — bring-up, rebuild proof, docs

Branch: `feature/k3s-bring-up`. Holds whatever fixes the live run exposes, plus the docs.

### Task 10: Live bring-up (owner confirms each billable step)

- [ ] **Step 1 (ask first):** "Create the ingest Pub/Sub subscription and BigQuery
  dataset, and the k3s VM, data disk, static IP and password in `mikroteenus`?" Then
  `make ingest-deploy` and `make k3s-create`. Expected: apply succeeds; `make k3s-ip`
  prints the address. Fill the ingest ConfigMap values from `terraform output` if Task 9
  left placeholders, and merge that as a fix.
- [ ] **Step 2:** `make k3s-kubeconfig`, `make k3s-tunnel` (background),
  `kubectl get nodes` → one `Ready` node; `gcloud compute ssh ... -- findmnt /mnt/data`
  → mounted from the data disk; `kubectl -n experiment-go get secret experiment-go-db` exists.
- [ ] **Step 3:** Owner runs `make k3s-flux-bootstrap` (needs their GitHub token).
  Expected: `flux get kustomizations` → infra, migrate, apps `Ready`.
- [ ] **Step 4:** Merge a change to `main` that touches a Go file (a comment is enough;
  `.md`, `deploy/**` and `docs/**` are ignored by publish). Expected within ~5 min: publish
  run green; Flux commit `... [skip ci]` on `main` bumping both tags; **no** publish run
  for that commit (`gh run list --workflow publish.yml`); `curl http://<ip>/healthz`
  `version` equals the new tag.
- [ ] **Step 5:** `make k3s-smoke` → PASS; `k6 run -e BASE_URL=http://<ip> loadtest/k6/smoke.js`
  (or the in-cluster job) → PASS.
- [ ] **Step 6:** `make ingest-smoke` → rows appear (`make bq-readings`); publish a
  non-XML message (`gcloud pubsub topics publish ... --message=garbage`) → an object in
  the quarantine bucket, message not redelivered (ingest log `outcome=quarantined` once).
- [ ] **Step 7:** `kubectl -n experiment-go delete pod -l app.kubernetes.io/name=experiment-go-ingest`
  while a large document is being processed (publish the full sample twice) → log shows
  `outcome=retry` or completion, never `quarantined` for that message.
- [ ] **Step 8:** Reboot test: `gcloud compute instances reset <vm>`; after boot, same
  tasks via `GET /api/v1/tasks`, `findmnt` OK, no `mkfs` in the startup log
  (`sudo journalctl -u google-startup-scripts`).
- [ ] **Step 9:** `gcloud compute firewall-rules list --format='table(name,sourceRanges.list(),allowed[].map().firewall_rule().list())'`
  → no `0.0.0.0/0` on 22 or 6443.

### Task 11: Rebuild runbook, proven, and the docs

**Files:**
- Modify: `deploy/README.md` (new "Phase: k3s" with costs, bring-up, rebuild runbook,
  teardown, gotchas), `README.md`, `AGENTS.md` (Quick facts, Key files, Subdirectories,
  Deployment state, Commands), `.env.example`

- [ ] **Step 1:** Create three tasks via `POST /api/v1/tasks`; note their ids.
- [ ] **Step 2 (ask first):** "Replace the k3s VM (data disk and password stay)?" →
  `make k3s-replace`.
- [ ] **Step 3:** `make k3s-kubeconfig`, tunnel, owner re-runs `make k3s-flux-bootstrap`;
  delete the stale deploy key in GitHub settings.
- [ ] **Step 4:** Expected: Flux `Ready`; `GET /api/v1/tasks` returns the three tasks
  with the same ids; migrate Job logs "no change".
- [ ] **Step 5:** Write the runbook exactly as executed (Steps 2–4), plus costs
  (e2-medium, static IP, two disks, Secret Manager) and teardown (`k3s-destroy`, then
  optionally `k3s-data-destroy`). AGENTS.md: deployment state now includes the k3s host;
  add the `k3s-*` targets to the "confirm before running" list.
- [ ] **Step 6:** Commit `docs: k3s phase, rebuild runbook`. Open PR 4, review, merge, clean up.
