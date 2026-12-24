# Infrastructure

Where experiment-go can run and the commands that put it there. Everything in the cloud is
created and destroyed by Terraform in `deploy/terraform/`, one root per cloud with an
identical variable and output contract, so the setup can be reused for any container +
database app. `make` targets wrap every step. **They create billable resources, and the
teardown ones destroy data.**

## Prerequisites

`gcloud` (logged in, with `gcloud auth application-default login` for Terraform),
Terraform 1.5 or newer and `kubectl`. The k3s route also needs the `flux` CLI and a GitHub
personal access token for the one-time bootstrap; the load tests need `k6`. Install
commands are in [deploy/README.md](../deploy/README.md) Phase 0, and what the token must
be allowed to do is in [gcp-infrastructure.md](gcp-infrastructure.md#bring-up-from-nothing).

## Where to read what

| Document | Covers |
| --- | --- |
| [gcp-infrastructure.md](gcp-infrastructure.md) | The k3s deployment on Google Cloud in depth: VM, network, identities, Flux, delivery pipeline, operations, cost |
| [gcp-resources.md](gcp-resources.md) | Seeing what exists in the GCP project, in the console and with `make gcp-resources` |
| [deploy/README.md](../deploy/README.md) | The walkthrough phase by phase: Cloud SQL, image, Cloud Run, ingest, GKE, performance tests, AWS, teardown, gotchas |
| [deploy/terraform/README.md](../deploy/terraform/README.md) | The Terraform contract. `gcp/README.md` and `aws/README.md` beside it hold the toggle files, import commands and troubleshooting |

## Targets

| Target | Where | Start with |
| --- | --- | --- |
| docker-compose | Local | `make up` |
| k3s on one Compute Engine VM, deployed by Flux | GCP | `make k3s-create` |
| Ingest layer: Pub/Sub, BigQuery, quarantine bucket | GCP | `make ingest-deploy` |
| Cloud Run with Cloud SQL | GCP | `make sql-create`, `make run-deploy` |
| GKE with Cloud SQL | GCP | `make gke-create`, `make k8s-deploy` |
| ECS Fargate with RDS | AWS | `make aws-sql-create`, `make aws-ecs-deploy` |
| EKS with RDS | AWS | `make aws-eks-create`, `make k8s-deploy CLOUD=aws` |

```
deploy/terraform/   gcp/ and aws/ roots; modules registry, database, serverless, kubernetes,
                    plus network on AWS and warehouse, messaging, k3s on GCP
deploy/k8s/         kustomize base + overlays: gke (Cloud SQL Auth Proxy sidecar, GKE load
                    balancer), eks (RDS host, TLS, NLB), k3s (applied by Flux, not by make)
deploy/flux/        what Flux deploys to the k3s cluster: infra → migrate → apps
deploy/scripts/     gcp-resources.sh, the read-only resource listing
make/               gcp.mk, aws.mk, k8s.mk (the k8s targets switch with CLOUD=gcp|aws)
loadtest/k6/        smoke.js, load.js, stress.js and a Job to run them in-cluster
```

## State

On 2026-12-24 only the GCP base layer (enabled APIs, Artifact Registry) is applied. The
k3s and ingest layers were torn down after 2026-12-15, so
[gcp-infrastructure.md](gcp-infrastructure.md) describes a setup that is not running at
the moment. Cloud SQL, Cloud Run and GKE are off, and AWS has never been applied.

`make gcp-resources PROJECT_ID=mikroteenus` is read-only and free, and shows what really
exists. `make gcp-config` and `make aws-config` show the resolved settings; `make tf-plan`
and `make aws-tf-plan` preview a change.

## Commands

Cloud SQL, Cloud Run and GKE, with the AWS mirror of each step:

```bash
make gcp-bootstrap                 # APIs + image repo            (AWS: make aws-bootstrap)
make sql-create                    # cheapest Cloud SQL Postgres  (AWS: make aws-sql-create)
make image-push                    # linux/amd64 image            (AWS: make aws-image-push)
make run-deploy && make run-smoke  # Cloud Run + k6 smoke         (AWS: make aws-ecs-deploy aws-ecs-smoke)
make gke-create                    # cheap zonal cluster, spot    (AWS: make aws-eks-create)
make k8s-deploy                    # kustomize overlay + Job      (AWS: make k8s-deploy CLOUD=aws)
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

Bring-up order, rebuild and the teardown levels are in
[gcp-infrastructure.md](gcp-infrastructure.md#operating-it). The ingest targets
(`make ingest-deploy`, `ingest-smoke`, `ingest-destroy`) are in the
[README](../README.md#ingest) and in [deploy/README.md](../deploy/README.md) Phase 4.

## Load tests

Three k6 scripts in `loadtest/k6/`, all taking `BASE_URL`: `smoke.js` (deploy check),
`load.js` (constant arrival rate, read-heavy mix) and `stress.js` (ramping load against
the burn endpoint).

```bash
make loadtest-stress BASE_URL=$(make -s k8s-url)             # watch the HPA react; knobs PEAK_RATE, BURN_MS
make loadtest-load BASE_URL=$(make -s k8s-url) RATE=100 DURATION=3m
make loadtest-cluster script=load.js RATE=200 DURATION=3m    # from inside the cluster
```

What to compare and what to expect is in [deploy/README.md](../deploy/README.md) Phase 7.

## Rules for changing it

- Cloud images are built with `make image-push` (buildx `linux/amd64`). A plain
  `docker build` on Apple Silicon produces arm64 images that crash with `exec format error`.
- A Terraform change goes into the module that owns the resource; the roots only wire
  modules. Variable and output names are identical in `gcp/` and `aws/` apart from the
  GCP-only and AWS-only lists in [deploy/terraform/README.md](../deploy/terraform/README.md).
  Check with
  `diff <(grep '^variable' deploy/terraform/gcp/variables.tf | sort) <(grep '^variable' deploy/terraform/aws/variables.tf | sort)`.
- Toggle files (`*.auto.tfvars`) hold only toggles (`create_*`, `image`). Terraform
  generates passwords into Secret Manager / Secrets Manager.
- The k8s base sets no CPU limit on the API container by design, so latency measurements
  are not throttled. Do not add one.
- `deploy/flux/clusters/k3s/flux-system/` is generated, and Flux rewrites the image tags in
  `deploy/k8s/overlays/k3s/`. Leave both alone.
- A new kind of GCP resource gets a section in `deploy/scripts/gcp-resources.sh`.
