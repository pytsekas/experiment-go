# GCP infrastructure

What experiment-go runs on in Google Cloud: one self-managed k3s node on a Compute Engine
VM, the managed services the ingest worker uses, and the GitOps pipeline that deploys to
it. The other places it can run, and the commands shared by all of them, are in
[infrastructure.md](infrastructure.md). How the application itself works is in
[application.md](application.md). Step-by-step
commands for every phase, including the Cloud Run and GKE alternatives, are in
[deploy/README.md](../deploy/README.md).

- [Overview](#overview)
- [Terraform layers](#terraform-layers)
- [Resource inventory](#resource-inventory)
- [Network and access](#network-and-access)
- [The VM](#the-vm)
- [Storage and what survives](#storage-and-what-survives)
- [Identity and credentials](#identity-and-credentials)
- [Inside the cluster](#inside-the-cluster)
- [Delivery pipeline](#delivery-pipeline)
- [Ingest data path](#ingest-data-path)
- [Operating it](#operating-it)
- [Cost](#cost)
- [Other targets in the same Terraform root](#other-targets-in-the-same-terraform-root)
- [Known limits](#known-limits)

## Overview

| Item | Value |
| --- | --- |
| Project | `mikroteenus` |
| Region and zone | `europe-north1`, `europe-north1-b` |
| Compute | One VM, `experiment-go-k3s`, running k3s (control plane and workloads on the same node) |
| Managed services | Pub/Sub, BigQuery, Cloud Storage, Secret Manager, Identity-Aware Proxy |
| Provisioning | Terraform in `deploy/terraform/gcp`, driven by `make` |
| Deploys | Flux pulls from GitHub; nothing pushes into the cluster |
| Images | GHCR, public: `ghcr.io/pytsekas/experiment-go` and `ghcr.io/pytsekas/experiment-go-ingest` |

Deployed as of 2026-12-15: the base layer, the ingest layer and both k3s layers. Cloud SQL,
Cloud Run and GKE are defined in the same Terraform root but switched off.

```mermaid
flowchart TB
    users["API clients"]
    operator["Operator laptop<br/>terraform, gcloud, kubectl, flux"]
    github["GitHub<br/>repository and GHCR images"]

    subgraph gcp["GCP project mikroteenus"]
        iap["Identity-Aware Proxy<br/>TCP forwarding"]
        pubsub[["Pub/Sub:<br/>subscription and dead-letter topic"]]

        subgraph vpc["VPC experiment-go-k3s, subnet 10.20.0.0/24"]
            subgraph vm["VM experiment-go-k3s: k3s on Debian 12"]
                traefik["Traefik ingress"]
                api["api pods"]
                pg["Postgres pod"]
                ingest["ingest pod"]
                flux["Flux controllers"]
                kapi["k3s API server and sshd"]
            end
            disk[("Data disk<br/>experiment-go-k3s-data")]
        end

        secret["Secret Manager:<br/>database password"]
        bq[("BigQuery:<br/>dataset energy")]
        bucket[("Cloud Storage:<br/>quarantine bucket")]
    end

    users -->|"HTTP 80 on the static IP"| traefik
    traefik --> api
    api --> pg
    pg --- disk
    operator -->|"SSH and kubectl"| iap
    iap -->|"22 and 6443"| kapi
    github -->|"Flux pulls manifests and image tags"| flux
    pubsub -->|"pull"| ingest
    ingest --> bq
    ingest --> bucket
    kapi -.->|"startup script reads once per boot"| secret
```

## Terraform layers

One Terraform root holds everything. Layers are switched on by small `*.auto.tfvars`
toggle files that the `make` targets write and remove; the next `terraform apply` creates
or destroys whatever the toggles say. Toggle files hold only booleans and an image
reference, never credentials.

```mermaid
flowchart TD
    base["Base layer, always on<br/>service APIs, Artifact Registry"]
    ingest["Ingest layer<br/>toggle create_ingest"]
    data["k3s data layer<br/>toggle create_k3s_data"]
    vmlayer["k3s VM layer<br/>toggle create_k3s"]
    grants["Grants for the VM service account on the<br/>subscription, dataset and bucket"]
    db["Cloud SQL<br/>toggle create_db"]
    run["Cloud Run<br/>toggle image"]
    gke["GKE<br/>toggle create_k8s"]

    base --> ingest
    base --> data
    data -->|"required by"| vmlayer
    ingest --> grants
    data --> grants
    base --> db
    db -->|"required by"| run
    base --> gke
```

| Layer | Toggle file | Created by | Removed by | Contains |
| --- | --- | --- | --- | --- |
| Base | none | `make gcp-bootstrap` | `terraform destroy` | Enabled service APIs, Artifact Registry repository `containers` |
| Ingest | `ingest.auto.tfvars` | `make ingest-deploy` | `make ingest-destroy` | Pub/Sub topic, subscription and dead-letter pair; BigQuery dataset, table and view; quarantine bucket; service account `experiment-go-ingest` |
| k3s data | `k3s-data.auto.tfvars` | `make k3s-create` | `make k3s-data-destroy` | Data disk, database password in Secret Manager, VM service account and its grants |
| k3s VM | `k3s.auto.tfvars` | `make k3s-create` | `make k3s-destroy` | VPC, subnet, static IP, VM, three firewall rules |

The split between the two k3s layers is what makes the VM disposable: turning `create_k3s`
off, or replacing the instance, leaves the disk and the password in place. `create_k3s`
without `create_k3s_data` fails the plan with a clear message.

Terraform state is a local file in `deploy/terraform/gcp/`, gitignored. It contains the
generated database password, so treat it as a credential and never commit it.

## Resource inventory

Names derive from the application name `experiment-go` and the project id. To check what
actually exists right now, run `make gcp-resources`; [gcp-resources.md](gcp-resources.md)
explains it and the console equivalents.

| Resource | Name | Layer |
| --- | --- | --- |
| VM | `experiment-go-k3s` (`e2-medium`, Debian 12, 20 GB `pd-balanced` boot disk) | k3s VM |
| VPC and subnet | `experiment-go-k3s`, `10.20.0.0/24` | k3s VM |
| Static external IP | `experiment-go-k3s` (print it with `make k3s-ip`) | k3s VM |
| Firewall rules | `experiment-go-k3s-http`, `-iap-ssh`, `-iap-api` | k3s VM |
| Data disk | `experiment-go-k3s-data` (20 GB `pd-balanced`) | k3s data |
| Secret | `experiment-go-k3s-db-password` | k3s data |
| VM service account | `experiment-go-k3s` | k3s data |
| Pub/Sub topic | `energy-consumption` | Ingest |
| Pub/Sub subscription | `experiment-go-ingest` | Ingest |
| Dead-letter topic and subscription | `experiment-go-ingest-dlq` | Ingest |
| BigQuery dataset | `energy`, with table `readings` and view `readings_current` | Ingest |
| Quarantine bucket | `mikroteenus-experiment-go-quarantine` | Ingest |
| Ingest service account | `experiment-go-ingest` | Ingest |
| Artifact Registry repository | `containers` (used by the Cloud Run and GKE paths, not by k3s) | Base |

## Network and access

The VM lives in its own VPC. The project's `default` network carries rules that allow SSH
from anywhere and would have applied to the VM, so it is not used. Only three rules exist,
all scoped to the VM's network tag:

```mermaid
flowchart LR
    internet["Internet<br/>0.0.0.0/0"]
    iaprange["IAP forwarding range<br/>35.235.240.0/20"]

    subgraph vm["VM experiment-go-k3s"]
        p80["tcp 80: Traefik"]
        p22["tcp 22: sshd"]
        p6443["tcp 6443: k3s API"]
    end

    internet -->|"experiment-go-k3s-http"| p80
    iaprange -->|"experiment-go-k3s-iap-ssh"| p22
    iaprange -->|"experiment-go-k3s-iap-api"| p6443
```

| Port | Open to | Used for |
| --- | --- | --- |
| 80 | Everyone | The API, through Traefik |
| 22 | IAP only | `gcloud compute ssh --tunnel-through-iap` |
| 6443 | IAP only | `kubectl` and `flux`, through `make k3s-tunnel` |

The Kubernetes API and SSH are never exposed to the internet. An operator reaches them
through an IAP tunnel, which authenticates with their Google account; they need IAP tunnel
access on the project (project owners have it).

Traefik routes only three paths to the API Service; everything else returns 404 at the
ingress:

| Path | Match |
| --- | --- |
| `/healthz` | Exact |
| `/readyz` | Exact |
| `/api/v1/tasks` | Prefix |

`/api/v1/burn` is enabled in the pods but not routed publicly. Reach it from inside the
cluster or with `kubectl port-forward`.

## The VM

`e2-medium` (2 shared vCPUs, 4 GB), on-demand by default; `k3s_spot = true` switches to
Spot. k3s is pinned to `v1.37.3+k3s1`. A version change applies to the next new VM, not the
running one.

k3s brings its own Traefik ingress controller, ServiceLB (which binds Traefik to the host's
port 80), CoreDNS, metrics-server and a NetworkPolicy controller. Nothing else is installed
on the host.

The VM configures itself with a startup script
(`deploy/terraform/gcp/modules/k3s/startup.sh.tftpl`) that runs on every boot and is
idempotent:

```mermaid
flowchart TD
    boot(["VM boots, the guest agent runs the startup script"]) --> wait["Wait for the data disk device"]
    wait --> probe{"Does blkid find a<br/>filesystem on the disk?"}
    probe -->|"yes"| mount["Add the fstab entry by UUID,<br/>mount /mnt/data"]
    probe -->|"blank, and lsblk agrees"| mkfs["Format ext4"]
    probe -->|"error, or the two disagree"| abort(["Stop. Never format on doubt"])
    mkfs --> mount
    mount --> mounted{"Is /mnt/data mounted?"}
    mounted -->|"no"| abort2(["Stop. k3s is not started"])
    mounted -->|"yes"| installed{"k3s binary and<br/>systemd unit present?"}
    installed -->|"no"| install["Install the pinned k3s version"]
    installed -->|"yes"| startk3s["Start k3s"]
    install --> startk3s
    startk3s --> ready["Wait for the node to be Ready"]
    ready --> dbsecret["Read the database password from Secret Manager,<br/>apply it as Secret experiment-go/experiment-go-db"]
    dbsecret --> done(["Flux and the workloads take over"])
```

Three safeguards in that script are worth knowing:

- **It formats only a disk that two tools agree is blank.** Any error aborts instead.
- **k3s cannot start without the data mount.** A systemd drop-in adds
  `RequiresMountsFor=/mnt/data`, so Postgres can never write its files onto the boot disk.
- **The password never appears in output or on a command line.** The Kubernetes Secret
  manifest is built completely before it is applied, so a failed fetch leaves the existing
  Secret untouched.

The script's output goes to the serial console and Cloud Logging:

```bash
gcloud compute instances get-serial-port-output experiment-go-k3s \
  --zone europe-north1-b --project mikroteenus | grep k3s-startup
```

## Storage and what survives

| Where | Holds | Lifetime |
| --- | --- | --- |
| Boot disk | Debian, k3s and its cluster state, pulled images, the Flux installation | Dies with the VM |
| Data disk, mounted at `/mnt/data` | Postgres data under `/mnt/data/postgres` | Until `make k3s-data-destroy` or `make k3s-teardown` |
| Secret Manager | The database password | Same as the data disk |
| BigQuery and the bucket | Readings and quarantined payloads | Until `make ingest-destroy` or `make k3s-teardown` |

Postgres is a single-replica StatefulSet on a static `local` PersistentVolume that points
at `/mnt/data/postgres`, with reclaim policy `Retain`. The namespace, the volume and its
claim carry `prune: disabled`, so removing them from git can never delete data.

| Operation | Cluster state | Postgres data | DB password | Static IP | Readings |
| --- | --- | --- | --- | --- | --- |
| VM reboot or hard reset | Kept | Kept | Kept | Kept | Kept |
| `make k3s-replace` | Lost; bootstrap Flux again | Kept | Kept | Kept | Kept |
| `make k3s-destroy` | Lost | Kept | Kept | Released | Kept |
| `make ingest-destroy` | Kept | Kept | Kept | Kept | Lost |
| `make k3s-teardown` | Lost | Lost | Lost | Released | Lost |

A hard reset has been tested on the live VM: the API was ready again after about 70
seconds, the disk was not reformatted and the existing rows were intact.
`make k3s-replace` has not been exercised yet.

The same thing as a lifecycle. Arrows are `make` targets:

```mermaid
flowchart LR
    base["Base<br/>APIs and Artifact Registry only"]
    running["Running<br/>VM, data disk and ingest exist"]
    parked["Parked<br/>VM and network gone,<br/>data disk, password and ingest kept"]

    base -->|"ingest-deploy, k3s-create"| running
    running -->|"k3s-replace"| running
    running -->|"k3s-destroy"| parked
    parked -->|"k3s-create"| running
    running -->|"k3s-teardown"| base
    parked -->|"k3s-teardown"| base
```

Every arrow into `Running` ends with a Flux bootstrap, because a new VM is an empty
cluster.

## Identity and credentials

### Service accounts

```mermaid
flowchart LR
    vmsa["experiment-go-k3s<br/>attached to the VM"]
    ingsa["experiment-go-ingest<br/>not used by k3s"]
    agent["Pub/Sub service agent"]

    dbsecret["Secret<br/>experiment-go-k3s-db-password"]
    logs["Cloud Logging"]
    sub["Subscription<br/>experiment-go-ingest"]
    ds["Dataset energy"]
    bkt["Quarantine bucket"]
    dlq["Topic<br/>experiment-go-ingest-dlq"]

    vmsa -->|"secretmanager.secretAccessor"| dbsecret
    vmsa -->|"logging.logWriter"| logs
    vmsa -->|"pubsub.subscriber"| sub
    vmsa -->|"bigquery.dataEditor"| ds
    vmsa -->|"storage.objectCreator"| bkt
    ingsa -->|"pubsub.subscriber"| sub
    ingsa -->|"bigquery.dataEditor"| ds
    ingsa -->|"storage.objectCreator"| bkt
    agent -->|"pubsub.subscriber"| sub
    agent -->|"pubsub.publisher"| dlq
```

Every grant is on a single resource, except `logging.logWriter`, which is project-wide.
The VM service account can read exactly one secret.

The ingest pod has no key file. It asks the VM's metadata server for a token and so acts as
the VM service account. `experiment-go-ingest` holds the same three data grants and exists
for running the worker somewhere other than this VM.

### Keeping the API away from those permissions

Any pod on the node could ask the metadata server for the same token. Two NetworkPolicies
stop the pods that have no business doing so:

```mermaid
flowchart LR
    api["api pods"]
    mig["migrate Job pods"]
    ing["ingest pod"]
    md["Metadata server<br/>169.254.169.254"]

    api --x|"blocked"| md
    mig --x|"blocked"| md
    ing -->|"allowed"| md
```

API and migrate pods may reach the pods in their own namespace (which is how they reach
Postgres), cluster DNS and the internet, but not `169.254.169.254`. This was checked on the live cluster: from an API pod the metadata
server is unreachable while Postgres and the internet work, and from the ingest pod it
answers.

### Where each credential lives

| Credential | Created by | Stored in | Reaches the workload as |
| --- | --- | --- | --- |
| Postgres password | Terraform (`random_password`, 32 characters) | Secret Manager, and the local Terraform state | Kubernetes Secret `experiment-go-db`, applied by the startup script |
| Flux deploy key | `flux bootstrap` | Kubernetes Secret `flux-system`; the public half is a read-write deploy key on the repository | Used by Flux to fetch manifests and push tag bumps |
| Cluster admin kubeconfig | k3s | `~/.kube/k3s-experiment-go.yaml` on the operator's machine, mode 600 | Used by `kubectl` and `flux` through the tunnel |
| GitHub token for bootstrap | The operator | The operator's shell only, for the duration of the bootstrap | Used once to register the deploy key |

Nothing in that table is in git. The images are public, so the cluster needs no registry
credential.

## Inside the cluster

Flux applies three Kustomizations in a fixed order. Each object has exactly one owner.

```mermaid
flowchart LR
    git["GitRepository flux-system<br/>branch main, polled every minute"]
    root["Kustomization flux-system<br/>deploy/flux/clusters/k3s"]
    infra["infra<br/>namespace, Postgres volume and claim,<br/>StatefulSet, Service"]
    migrate["migrate<br/>ConfigMap, ServiceAccount,<br/>migration Job and its NetworkPolicy"]
    apps["apps<br/>api Deployment, Service, HPA, PDB,<br/>Ingress, NetworkPolicy, ingest"]

    git --> root
    root --> infra
    infra -->|"must be Ready"| migrate
    migrate -->|"Job must succeed"| apps
```

| Kustomization | Path | Notes |
| --- | --- | --- |
| `infra` | `deploy/k8s/overlays/k3s/infra` | Postgres has to be up before anything connects to it |
| `migrate` | `deploy/k8s/overlays/k3s/migrate` | Runs `api migrate up` with the new image. `force: true` recreates the Job on a new tag, because Jobs are immutable. The Job is kept after it finishes, otherwise Flux would re-run it on every reconcile |
| `apps` | `deploy/k8s/overlays/k3s` | Rolls out only after the schema is in place |

Workloads in namespace `experiment-go`:

| Workload | Kind | Replicas | Notes |
| --- | --- | --- | --- |
| `experiment-go` | Deployment | 2, HPA 2 to 10 at 60% of the 100m CPU request | Rolling update with `maxUnavailable: 0`; `preStop` sleep of 5 s; no CPU limit |
| `experiment-go-ingest` | Deployment | 1, HPA 1 to 3 at 70% CPU | 150 s termination grace so an in-flight message can finish |
| `postgres` | StatefulSet | 1 | `postgres:17-alpine`, data on the VM's data disk |
| `experiment-go-migrate` | Job | One run per image tag | Same image as the API |

The API, migrate and ingest containers run as non-root with a read-only root filesystem and
all capabilities dropped. The Postgres pod does not: its init container runs as root to
fix the ownership of the data directory. Flux's own controllers (source, kustomize, helm, notification,
image-reflector, image-automation) run in `flux-system`.

## Delivery pipeline

Every push to `main` that changes code deploys itself. Nothing outside the cluster has
credentials for it: the cluster pulls.

```mermaid
sequenceDiagram
    autonumber
    participant Dev as Developer
    participant GH as GitHub main
    participant CI as GitHub Actions
    participant REG as GHCR
    participant IMG as Flux image controllers
    participant KC as Flux kustomize-controller
    participant K as k3s workloads

    Dev->>GH: merge a pull request
    GH->>CI: start publish.yml
    CI->>CI: run ci.yml
    CI->>REG: push api and ingest as main-RUN-SHA7
    IMG->>REG: scan tags every minute
    IMG->>GH: commit the new tag under deploy/k8s/overlays
    Note over GH,CI: No new publish run for that commit
    KC->>GH: fetch main
    KC->>K: migrate: recreate the Job, wait for success
    KC->>K: apps: rolling update of api and ingest
```

- **Tags** have the form `main-<run number>-<short sha>`. Flux picks the highest run
  number; the hash is there only to trace an image back to its commit.
- **The bump commit does not loop.** It touches only `deploy/`, which `publish.yml` ignores,
  and its message carries `[skip ci]`. Either guard alone would be enough.
- **Timing.** After the images are pushed, Flux needs a few minutes: up to one for the tag
  scan, up to five for the automation interval, then the reconcile. Most of the wait
  between merge and rollout is CI.
- **Rollback** is a `git revert` of the change itself, which publishes a new image with a
  higher run number. Reverting only Flux's bump commit does not hold: the automation would
  bump the tag again within minutes. To pin an older tag by hand, suspend the automation
  first with `flux suspend image update flux-system`.

Check what is live:

```bash
curl -s http://$(make -s k3s-ip PROJECT_ID=mikroteenus)/healthz   # the version is the image tag
flux get kustomizations --kubeconfig ~/.kube/k3s-experiment-go.yaml
flux get images all --kubeconfig ~/.kube/k3s-experiment-go.yaml
```

## Ingest data path

```mermaid
flowchart LR
    pub["Publisher"] --> topic[["Topic<br/>energy-consumption"]]
    topic --> sub["Subscription experiment-go-ingest<br/>ack deadline 60 s<br/>retry backoff 10 s to 600 s"]
    sub -->|"pull"| worker["ingest pod"]
    sub -->|"after 5 delivery attempts"| dlqt[["Topic<br/>experiment-go-ingest-dlq"]]
    dlqt --> dlqs["Subscription experiment-go-ingest-dlq<br/>keeps messages 7 days"]
    worker -->|"append"| table[("Table energy.readings<br/>partitioned by day")]
    table --> view["View energy.readings_current<br/>latest row per key"]
    worker -->|"rejected payloads"| bucket[("Quarantine bucket<br/>objects deleted after 90 days")]
```

| Piece | Setting | Why |
| --- | --- | --- |
| Subscription | Pull, ack deadline 60 s | The worker pulls from inside the cluster, so nothing has to be reachable from outside |
| Dead-letter policy | 5 delivery attempts | A message that keeps failing transiently ends up somewhere it can be inspected |
| Dead-letter subscription | 7-day retention | Nothing consumes the dead-letter topic; this keeps the messages retrievable |
| `readings` table | Partitioned by day on `interval_start`, clustered by metering point, direction and measure; `deletion_protection` on | "This meter, this month" scans megabytes, not the table |
| `readings_current` view | Latest `ingested_at` per metering point, interval, direction and measure | Resolves redeliveries and corrections without updates |
| Bucket | Uniform access, 90-day lifecycle | A persistent upstream defect cannot accumulate cost forever |

There are two failure parking places, for two kinds of failure: the **quarantine bucket**
receives payloads the worker rejected as permanently bad, and the **dead-letter topic**
receives messages that kept failing for transient reasons.

`ingest_create_topic = false` makes Terraform reference a topic another system owns
(optionally in another project via `ingest_topic_project`) instead of creating one.

## Operating it

Pass `PROJECT_ID=mikroteenus` to every target unless `make gcp-config` already shows that
project. All of these create or destroy billable resources.

### Bring-up from nothing

```bash
make gcp-bootstrap PROJECT_ID=mikroteenus    # once: APIs and Artifact Registry
make ingest-deploy PROJECT_ID=mikroteenus    # subscription, dataset, bucket
make k3s-create PROJECT_ID=mikroteenus       # data layer and VM; first boot takes about a minute
make k3s-kubeconfig PROJECT_ID=mikroteenus   # writes ~/.kube/k3s-experiment-go.yaml
make k3s-tunnel PROJECT_ID=mikroteenus       # keep it open in its own terminal

export GITHUB_TOKEN=<token>                  # in your own terminal, never in a file
make k3s-flux-bootstrap

make k3s-smoke PROJECT_ID=mikroteenus        # API through the public IP
make ingest-smoke PROJECT_ID=mikroteenus     # publish a document, wait for its rows
```

The token is a fine-grained personal access token limited to this repository with
`Administration: Read and write` (to register the deploy key), `Contents: Read and write`
and `Metadata: Read-only`. After the bootstrap Flux uses the deploy key, not the token.

### Day to day

```bash
make k3s-tunnel PROJECT_ID=mikroteenus                 # terminal 1
export KUBECONFIG=~/.kube/k3s-experiment-go.yaml       # terminal 2
kubectl -n experiment-go get pods
kubectl -n experiment-go logs deploy/experiment-go-ingest
flux get all -A
make bq-readings PROJECT_ID=mikroteenus                # latest rows in readings_current
```

### Rebuild the VM

After `make k3s-replace`, or `make k3s-destroy` followed by `make k3s-create`:

1. `make k3s-kubeconfig`, then `make k3s-tunnel`. The new VM has a new cluster certificate.
2. Delete the old deploy key: `gh repo deploy-key list -R pytsekas/experiment-go`, then
   `gh repo deploy-key delete <id> -R pytsekas/experiment-go`.
3. `make k3s-flux-bootstrap`.
4. Expected result: Flux recreates the volume at the same path, Postgres finds its existing
   files, and the migration Job reports nothing to do.

### Teardown

| Goal | Command | Loses data |
| --- | --- | --- |
| Stop paying for the VM | `make k3s-destroy` | No |
| Remove the ingest layer | `make ingest-destroy` | Readings and quarantined payloads |
| Remove everything this deploy created | `make k3s-teardown` | Everything |

`make ingest-destroy`, `make k3s-data-destroy` and `make k3s-teardown` ask you to type
`DELETE` first. `make k3s-destroy`, `make k3s-replace` and `make teardown-all` run without
a prompt: they lose no data, but they do delete the VM. The full table, the order to run
them in and the leftovers to clean up by hand are in
[deploy/README.md](../deploy/README.md#teardown).

### Things that bite

- **A new pod is fenced a moment after it starts.** The NetworkPolicy controller syncs
  periodically, so a pod can reach the metadata server for its first seconds. Wait before
  testing the fence.
- **`make ingest-publish` cannot send large files from macOS.** It passes the document as a
  command-line argument, and a document over about 1 MB exceeds the argument limit, so
  nothing is published. Publish large documents with a client library instead.
- **`make ingest-destroy` while k3s is up** leaves the ingest pod crash-looping against a
  subscription that no longer exists. Destroy the VM first, or redeploy ingest.
- **Schema before image.** Add a BigQuery column with Terraform before deploying the image
  that writes it. The reverse order quarantines and acks every message in between.
- **Deploys wait on CI.** The `check-api-deps` step has taken 20 to 35 minutes on GitHub's
  runners, which is most of the time between a merge and its rollout.

## Cost

Approximate monthly cost while everything is running, at on-demand list prices for
`europe-north1`. Check the [pricing calculator](https://cloud.google.com/products/calculator)
before relying on these.

| Item | Approx. per month |
| --- | --- |
| `e2-medium` VM, on-demand | $25 to $30 |
| Two 20 GB `pd-balanced` disks (boot and data) | $4 to $5 |
| Static external IPv4 address in use | $3 to $4 |
| Secret Manager, Pub/Sub, BigQuery, Cloud Storage at this volume | Under $1 |
| **Total** | **About $35** |

`make k3s-destroy` removes the VM, its boot disk and the IP, which leaves the data disk
(about $2) and the ingest storage. GHCR is free for public images.

## Other targets in the same Terraform root

The repository can also run the API on managed services. These layers are off today, and
the walkthrough for each is in [deploy/README.md](../deploy/README.md).

| Target | Toggle | Make target | What it creates |
| --- | --- | --- | --- |
| Cloud SQL | `create_db` | `make sql-create` | `db-f1-micro` Postgres 17, password in Secret Manager |
| Cloud Run | `image` | `make run-deploy` | Cloud Run service on the Cloud SQL socket, scale 0 to 5. Needs Cloud SQL |
| GKE | `create_k8s` | `make gke-create` | Zonal cluster with a spot node pool, Workload Identity to Cloud SQL |

`deploy/terraform/aws` mirrors the same contract for AWS and has never been applied.

## Known limits

This is a single-node experiment host, and these gaps are deliberate or still open:

- **Plain HTTP.** Port 80 only, no TLS and no domain name.
- **No authentication on the tasks API.** Anyone who knows the IP can read and write tasks.
  Add authentication before storing anything real.
- **No high availability.** One VM runs the control plane, the database and the workloads.
  A VM outage is an API outage.
- **No database backups.** The data disk has no snapshot schedule.
- **Local Terraform state.** It lives on one machine; losing it means importing every
  resource again.
- **No central logs or metrics.** Only the startup script's output reaches Cloud Logging.
  Pod logs are read with `kubectl logs`.
- **Autoscaling adds no capacity.** The API's HPA allows up to 10 replicas, but they all
  share one node's two vCPUs. The limits were sized for a multi-node cluster.
