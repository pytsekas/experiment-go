# Self-managed k3s on GCP, deployed from GitHub — design

Date: 2026-12-11. Status: draft, awaiting approval.

## Intent

The service is meant to become an ultra-fast API; its business logic comes later. This
piece of work builds the delivery path first: the smallest container this app can ship,
built by GitHub on every push to `main`, running on a Kubernetes cluster in GCP that the
owner runs themselves, control plane included. The existing `tasks` CRUD and health
endpoints are the placeholder workload; the ingest role (ENTSO-E documents from Pub/Sub
into BigQuery) moves onto the same cluster as a separately scaled workload.

## Precondition: a green `main`

`main` does not build today: commit `f8cafbb` calls `xmlfmt.NewEnergyAccount` in
`cmd/api/main.go`, but the files defining it were never committed (the CI run on
`f8cafbb` failed). Owner's decision: **land them first, as they are.** Step 0 of the plan
is a branch with exactly the untracked parser files —
`internal/consumption/xmlfmt/energyaccount.go`, `xmlfmt.go`, `energyaccount_test.go`,
`energyaccount_malformed_test.go`, `helpers_test.go`, `testdata/energyaccount-valid.xml`
— CI green, merged. The root-level `energy_account_market_document-full.xml` is not part
of it unless a test reads it (builder checks). Fixing defects those files turn out to
have is in scope for step 0; extending the parser is not. Everything below starts from
that green `main`.

## Goals

1. The API ships as its own binary and image, with none of the Google Cloud / gRPC
   libraries linked in. Target image size: about 17 MB (the stripped API-only binary was
   measured at 16 MB; today's single binary is 51 MB, the image larger still).
2. The ingest role ships as a second binary and image.
3. A k3s cluster on Compute Engine in project `mikroteenus`, `europe-north1-b`, created
   by Terraform and run by the owner (upgrades, state, ingress, storage are theirs).
4. Every push to `main` that passes CI builds both images, pushes them to GHCR, and Flux
   inside the cluster rolls them out and records the new tags as a commit in the repo.
5. `api` and `ingest` scale independently (separate Deployments and HPAs).
6. Ingest consumes Pub/Sub through a **pull** subscription; nothing about it is reachable
   from the internet.
7. **Replacing the VM keeps the Postgres data and its password.** Owner's decision. A
   documented, tested rebuild runbook brings a new VM back to the same data.

## Non-goals (this phase)

- API business logic or performance tuning beyond the image and process shape.
- TLS and a hostname for the API (plain HTTP on the static IP for now).
- Multi-node clusters or high availability. One VM to start; adding workers should be a
  variable change, but it is not built or tested here.
- Automated Postgres backups (snapshots of the data disk are the obvious follow-up). VM
  replacement must not lose data (goal 7); losing the disk itself is out of scope.
- Shipping cluster logs/metrics to Cloud Logging/Monitoring. `kubectl logs` / `top` only.
- Per-workload GCP identity (workload identity federation for a self-managed cluster).
- AWS parity for the k3s path. The GKE and EKS paths stay as they are.

## Anti-goals (would make this a failure even if it works)

- A network hop inside an API request (no gateway/backend split of router and logic).
- The cluster API (6443) or SSH open to the internet.
- Any credential committed to git. The repo is **public**.
- A CI loop: Flux's tag-bump commit triggering another image build.
- Breaking the existing local workflow (`make up`, `make run`, `make smoke`, `make check`).

## Constraints found in the repo

- `internal/httpapi` today imports 84 Google Cloud / gRPC packages through the push
  ingest handler (`ingest.go`) and its OIDC verifier (`oidc.go`). Splitting `main.go`
  alone does not shrink the API binary; the push handler has to leave `httpapi`.
- The repo is public, so a public GHCR image needs no pull credentials. The ruleset on
  `main` forbids deletion and force-push and requests Copilot review; it does **not**
  require pull requests, so Flux can commit directly to `main`.
- Nothing billable is deployed today (no `*.auto.tfvars`), so the Cloud Run ingest
  service exists only in code; removing it touches no live resource.
- AGENTS.md parity rule: GCP and AWS roots must declare the same variables, apart from a
  documented exception list.
- AGENTS.md: cloud targets that create or destroy billable resources need the owner's
  confirmation before they run.

## Approaches considered

**Cluster**

| Option | Trade-off |
| --- | --- |
| **k3s on own VMs — chosen** | Owner runs the control plane; light enough for one small VM. Owner owns upgrades, cluster state, ingress, TLS. |
| kubeadm on own VMs | Most to learn, most to keep running (etcd, CNI, cert rotation, cloud LB integration). |
| Keep GKE Standard | Least work; Google runs the control plane, contrary to "manage it myself". |

**Getting a new version into the cluster**

| Option | Trade-off |
| --- | --- |
| **Cluster pulls (Flux) — chosen** | Cluster API stays private, GitHub holds no cluster credentials; one more component to run; deploy visible as a git commit. |
| Actions pushes with kubeconfig | Whole deploy in one workflow log; 6443 open to GitHub's IP ranges; a leaked kubeconfig = cluster admin. |
| Self-hosted runner in cluster | API private, deploy in the workflow; runner eats a small cluster's resources and runs workflow code beside the app. |

**Small image**

| Option | Trade-off |
| --- | --- |
| **Two binaries — chosen** | ~17 MB API image; future API code cannot drag cloud libraries back in; touches `main.go`, router wiring, Terraform, some tests. |
| One binary, build tag | Less code movement; every check must run per tag or the tagged half rots. |
| Base image only | ~52 MB; almost no code change. |
| UPX on top (rejected) | ~5 MB binary, but decompression on every start and higher memory: against "fast". |

**Registry:** GHCR — chosen (public repo, `GITHUB_TOKEN` pushes, no pull credentials;
the release workflow already uses it). Artifact Registry would need GitHub→GCP federation
for the push and a kubelet credential provider on the VM, because automatic GCP
credentials for image pulls only exist on GKE.

**Ingest transport:** pull subscription — chosen once the owner said Pub/Sub can stay
internal. Push needs a public HTTPS endpoint with a valid certificate.

**Trigger:** every push to `main` — chosen. Version tags keep cutting releases as today.

**VM replacement:** data and password survive — chosen over "playground, loss is fine".

## Design

### 1. Two binaries

- `cmd/api`: config → logger → optional migrate → pool → router → serve. Keeps the
  `api migrate ...` subcommand. Serves `/healthz`, `/readyz`, `/api/v1/tasks...`,
  optional `/api/v1/burn`. No ingest code.
- `cmd/ingest`: config → logger → BigQuery sink, GCS quarantine, parser registry (both
  xmlfmt formats) → Pub/Sub subscriber → a small HTTP server for `/healthz` and
  `/readyz` only (cluster-internal, for probes).
- The push handler (`internal/httpapi/ingest.go`) and OIDC verifier (`oidc.go`) and
  their tests are **deleted**: with pull there is no push request to authenticate.
- `internal/httpapi` must end up importing no `cloud.google.com/...` or
  `google.golang.org/grpc` package.
- CI guard: a step that fails if
  `go list -deps ./cmd/api | grep -E '^(cloud\.google\.com|google\.golang\.org/(grpc|api))'`
  prints anything. This is what keeps goal 1 true after the business logic lands.

### 2. Ingest over a pull subscription

A subscriber loop (Pub/Sub Go client; confirm the current major version and its
`Receive` API in the docs at implementation time) hands each message to the existing
`consumption.Service.Ingest`. The decision table is the one the push handler encodes
today, translated to ack/nack:

| Outcome of `Ingest` | Action |
| --- | --- |
| success | ack; log `outcome=stored` with readings count and duration |
| `errors.Is(err, consumption.ErrTransient)` | nack; log `outcome=retry` |
| any other error | quarantine payload to GCS, then ack; log `outcome=quarantined` |
| quarantine itself fails | log the failure, still ack (a retry cannot parse it either) |

- Flow control: parsing is CPU-bound, so outstanding messages per pod are capped low
  (the Cloud Run setup used concurrency 1). Configurable, default 1.
- Shutdown: SIGTERM cancels the receive context; in-flight messages finish or are
  nacked; `terminationGracePeriodSeconds` exceeds the longest expected parse plus BigQuery
  append (the Cloud Run setup allowed 120 s).
- Readiness: ready once the subscriber is receiving; `/healthz` never touches GCP.
- The dead-letter topic and its retention subscription stay as they are; dead-letter
  policies work for pull subscriptions too.

Config changes (`internal/config`): `PUBSUB_SUBSCRIPTION` (new, required for ingest),
an outstanding-messages setting; `ENABLE_INGEST_ENDPOINT`, `PUBSUB_AUDIENCE`,
`PUBSUB_PUSH_SERVICE_ACCOUNT` removed (the binary now decides the role). The DSN stays
required for `api` and is not required for `ingest`. `BQ_*`, `QUARANTINE_BUCKET`,
`INGEST_BATCH_ROWS` unchanged.

### 3. Images (`Dockerfile`)

One Dockerfile, two final targets selected with `--target`:

- `api`: `FROM scratch`. Copy the static binary, `/etc/ssl/certs/ca-certificates.crt`
  (for a future `sslmode=require`), and a minimal `/etc/passwd` for uid 10001; `USER
  10001:10001`. No `tzdata` (no code uses `time.LoadLocation`), no `curl`.
- `ingest`: `FROM gcr.io/distroless/static-debian12:nonroot` (CA certs and tzdata
  included, nothing else).
- The Docker `HEALTHCHECK` is removed (there is no `curl` in `scratch`); Kubernetes
  probes cover the cluster. `docker-compose.yml` defines no healthcheck for `api`, so
  compose is unaffected.
- Images are built for `linux/amd64` only in the main-branch pipeline (the VM is amd64;
  this also keeps builds fast). `release.yml` keeps its multi-arch build but publishes
  both images.

### 4. GitHub pipeline

- On push to `main`, after the existing lint/test job passes: build and push
  `ghcr.io/pytsekas/experiment-go` (api) and `ghcr.io/pytsekas/experiment-go-ingest`,
  tagged `main-<run_number>-<short_sha>`. `VERSION` build-arg = that tag, so `/healthz`
  reports what is running.
- Pull requests keep building both images without pushing, plus the existing smoke
  test (the binary must exit non-zero with no config).
- No CI loop, two guards: publishing lives in its own workflow file with `paths-ignore`
  for `deploy/**` and `docs/**` (`paths-ignore` is per workflow, not per job), and Flux's
  commit message carries `[skip ci]`.
- One-time manual step: set both GHCR packages to **public** after the first push (new
  packages default to private).

### 5. Terraform: the k3s host (GCP root only)

A new module next to `kubernetes` (GKE), e.g. `modules/k3s`, behind a new toggle
`create_k3s`. It provisions:

- A reserved static external IP.
- One VM (default `e2-medium`, variable), on-demand by default with a `spot` variable.
  The boot disk holds the OS and k3s state and is disposable.
- A **separate persistent data disk** with its own lifecycle: replacing or destroying the
  VM leaves it in place (`prevent_destroy` or a separate toggle; only an explicit
  teardown target deletes it). The startup script formats it only when it is blank, and
  mounts it at a fixed path (e.g. `/mnt/data`) via its stable `/dev/disk/by-id/google-*`
  name.
- Postgres password: `random_password` in Terraform, stored in Secret Manager (the
  pattern the root already uses for `database_url`). The VM's service account gets
  accessor rights on that one entry only. After k3s is up, the startup script creates or
  updates the Kubernetes Secret from it, so a new VM gets the same password with no
  manual step. The value is never written to tfvars, git, or logs.
- The VM runs as a service account created by this module. When `create_ingest` is on,
  the root grants it what ingest needs (BigQuery write via the warehouse module,
  quarantine `objectCreator`, `pubsub.subscriber` on the ingest subscription), either by
  reusing `google_service_account.ingest` or by granting the VM's account. The builder
  decides which, but `create_k3s` must also work with `create_ingest` off. Scope
  `cloud-platform`.
- A startup script that installs k3s at a **pinned version** with `--tls-san <static IP>`,
  keeping the bundled Traefik and ServiceLB (Traefik binds 80 on the VM's IP; no GCP load
  balancer).
- Firewall: TCP 80 from anywhere; SSH only from IAP's range (`35.235.240.0/20`);
  6443 never from `0.0.0.0/0`. kubectl reaches the API through an IAP tunnel.
- Outputs: static IP, VM name, zone.

Make targets in `make/gcp.mk` (names are the builder's): create/destroy the host
(writing/removing a toggle file like `k3s.auto.tfvars`, matching `gke-create`), fetch a
kubeconfig over IAP with the server address rewritten to the local tunnel port, open the
tunnel, bootstrap Flux, smoke-test `http://<static IP>`, and a separate explicit target
that deletes the data disk.

The new GCP-only variables join the documented parity exception list (AGENTS.md and
`deploy/terraform/README.md`).

### 6. Ingest's Terraform, from push to pull

- `modules/messaging`: drop `push_config`, `push_endpoint`, `audience`,
  `push_service_account` and the `push_token_creator` binding; keep ack deadline,
  retry policy, dead-letter policy, the Pub/Sub agent's DLQ bindings and the DLQ
  retention subscription.
- Root: remove `module.ingest_service` (Cloud Run), `google_service_account.pubsub_push`,
  `google_cloud_run_v2_service_iam_member.push_invoker`, and the variables
  `ingest_audience`, `ingest_cpu`, `ingest_memory` (and their AWS counterparts if
  present, keeping parity). `module.messaging` no longer waits on an image.
- The ingest workload's environment moves from `local.ingest_env` into the k3s manifests.

### 7. Cluster contents and Flux layout

```
deploy/
  k8s/
    base/                  # unchanged, still shared by gke/eks
    overlays/k3s/          # new
      kustomization.yaml   # base + images: (Flux rewrites these tags)
      postgres.yaml        # StatefulSet postgres:17-alpine, Service, and a static
                           # PV (local volume at a fixed path on the data disk,
                           # e.g. /mnt/data/postgres) + PVC bound to it by name
      ingress.yaml         # Traefik Ingress: / -> api Service
      configmap-patch.yaml # DSN host = postgres Service, sslmode=disable
      ingest.yaml          # ingest Deployment, HPA, ConfigMap
  flux/
    clusters/k3s/
      flux-system/         # written by `flux bootstrap`
      infra.yaml           # Flux Kustomization: postgres (wait: true)
      migrate.yaml         # Flux Kustomization: migrate Job, force: true, dependsOn infra
      apps.yaml            # Flux Kustomization: api + ingest, dependsOn migrate
      images.yaml          # ImageRepository x2, ImagePolicy x2, ImageUpdateAutomation
```

- Flux is bootstrapped from the laptop with `flux bootstrap github` (once per VM;
  re-running bootstrap on a new VM reuses the `flux-system` manifests already in git;
  each run needs a GitHub token, after which Flux holds a write deploy key) with the extra
  components `image-reflector-controller` and `image-automation-controller`.
- `ImagePolicy` selects the highest `<run_number>` from tags matching
  `^main-(?P<n>[0-9]+)-[0-9a-f]+$`. `ImageUpdateAutomation` commits to `main` with a
  message containing `[skip ci]`.
- Migrations keep the existing Job pattern. A Job's pod template is immutable, so the
  migrate Kustomization uses `force: true` (recreate on change) and apps depend on it.
- Postgres volume: **static** PersistentVolume pointing at the fixed data-disk path, with
  the PVC binding to it explicitly (`storageClassName: ""` and `volumeName`), reclaim
  policy `Retain`. Not dynamic local-path provisioning, which would create a fresh
  `pvc-<uid>` folder on a new VM and leave the old data unused.
- Postgres password: the Kubernetes Secret the startup script creates from Secret
  Manager (§5). Flux does not manage it and it is never in git.
- HPAs for both Deployments (k3s ships metrics-server). The API keeps no CPU limit, as
  in base. `ENABLE_BURN_ENDPOINT=true` as in the other clusters.

### 8. Rebuild runbook

In `deploy/README.md`, and tested once for real:

1. `terraform apply -replace` on the VM (or a make target wrapping it). The data disk and
   the Secret Manager password stay.
2. The startup script installs k3s, mounts the existing data disk without formatting it,
   and creates the Postgres Secret from Secret Manager.
3. Fetch a new kubeconfig over IAP and re-run Flux bootstrap (needs a GitHub token for
   that run; the old deploy key can be deleted).
4. Flux applies infra → migrate → apps; the static PV binds to the old data folder;
   migrations are a no-op; the API serves the old rows.

## Acceptance criteria

0. Step 0 merged: `main` builds and CI is green before any other work lands.
1. `docker image ls` shows the `api` image at or below 20 MB; the CI guard from §1 is in
   place and passes; `make check` passes.
2. Unit tests cover the subscriber's decision table (stored / transient / permanent /
   quarantine-fails) against stubs that fail on unconfigured calls, in the repo's style.
3. `make up` + `make smoke` still work locally.
4. With the owner's confirmation: Terraform creates the VM; k3s is running; Flux is
   bootstrapped; a push to `main` produces a running pod whose `/healthz` version equals
   the new tag, and a Flux commit recording that tag, with no second CI run triggered.
5. `curl http://<static IP>/api/v1/tasks` CRUD works against the in-cluster Postgres;
   `loadtest/k6/smoke.js` passes against `BASE_URL=http://<static IP>`.
6. A message published to the ingest topic lands as rows in BigQuery; a malformed one
   lands in the quarantine bucket and is acked.
7. `gcloud compute firewall-rules list` shows no rule exposing 22 or 6443 to
   `0.0.0.0/0`.
8. Rebuild test: create tasks, run the §8 runbook, and the same tasks come back from
   `GET /api/v1/tasks` on the new VM.
9. README, AGENTS.md, `.env.example`, `deploy/README.md` (a k3s phase with costs,
   teardown and the rebuild runbook) describe the new binaries, variables, make targets
   and flow.

## Left to the builder

- Package and module names (`modules/k3s`, `cmd/ingest` internals, where the subscriber
  lives — `internal/consumption/pubsub` or similar).
- Exact k3s version pin, VM image, startup-script details, data-disk mount mechanics.
- Whether ingest's health server reuses `httpapi` pieces or is a tiny `net/http` mux.
- How the one overlay is split into the paths the three Flux Kustomizations point at.
- Reaching 6443 over IAP: an IAP TCP tunnel straight to 6443 (firewall rule from the IAP
  range only) or an SSH tunnel over IAP.
- Splitting delivery into PRs. Suggested order: (0) land the energy-account parser;
  (1) binary split, Dockerfile, CI image publish; (2) ingest pull + messaging Terraform;
  (3) k3s Terraform, overlay, Flux, rebuild runbook.

## Calls made without the owner (check these)

- One `e2-medium` on-demand VM; `spot` is available as a variable.
- Postgres inside k3s instead of Cloud SQL.
- API exposed as plain HTTP on the static IP through Traefik; no hostname or TLS yet.
- Ingest authenticates to GCP through the VM's service account, so every pod on the VM
  can use those roles, the API included.
- The startup script, not a manual step, restores the DB password on a new VM.
- The main-branch pipeline builds `linux/amd64` only; releases stay multi-arch.
- Image tags `main-<run_number>-<short_sha>`; Flux commits tag bumps straight to `main`.
- Migrations stay a Job (Flux `force: true`), not `MIGRATE_ON_START`.
- The `api` image is `scratch`; `ingest` is `distroless/static:nonroot`.
