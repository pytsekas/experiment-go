# Seeing what is in the GCP project

How to find out which resources exist in the `mikroteenus` project, from the terminal and
in the Google Cloud console. What those resources are for is in
[gcp-infrastructure.md](gcp-infrastructure.md).

- [Quick answer](#quick-answer)
- [From the terminal](#from-the-terminal)
- [In the console](#in-the-console)
- [What should be there](#what-should-be-there)
- [Snapshot of 2026-12-15](#snapshot-of-2026-12-15)

There are three different questions, and each has its own best tool:

| Question | Best tool |
| --- | --- |
| What exists? | `make gcp-resources`, or Asset Inventory in the console |
| What costs money? | Billing reports in the console |
| What does this repository manage? | `terraform state list` |

## Quick answer

```bash
make gcp-resources PROJECT_ID=mikroteenus
```

It prints the resources of the services this project uses, grouped by service, in about
half a minute. It is read-only: it runs only list commands and never creates, changes or
enables anything. For a list that is exhaustive across every resource type, see
[Everything in one list](#everything-in-one-list).

## From the terminal

Sign in once with `gcloud auth login`. The script needs `gcloud` and its `bq` component.

### The script

`deploy/scripts/gcp-resources.sh` is what `make gcp-resources` runs.

```bash
make gcp-resources PROJECT_ID=mikroteenus                          # every section
make gcp-resources PROJECT_ID=mikroteenus only="compute network"   # only these
make gcp-resources PROJECT_ID=mikroteenus only=assets              # one flat list of everything

deploy/scripts/gcp-resources.sh -p mikroteenus pubsub bigquery     # the same, without make
deploy/scripts/gcp-resources.sh -h                                 # help
```

Pass `PROJECT_ID` unless `make gcp-config` already shows the project you mean. Without it,
the script falls back to the gcloud default project.

| Section | Lists |
| --- | --- |
| `compute` | VM instances, disks, disk snapshots |
| `network` | External IP addresses, VPC networks, firewall rules, forwarding rules (load balancers) |
| `k8s` | GKE clusters |
| `run` | Cloud Run services |
| `sql` | Cloud SQL instances |
| `pubsub` | Topics and subscriptions |
| `bigquery` | Datasets, and the tables and views in each |
| `storage` | Cloud Storage buckets |
| `registry` | Artifact Registry repositories and their size |
| `secrets` | Secret Manager entries, by name. Values are never read |
| `iam` | Service accounts |
| `apis` | Enabled service APIs |
| `assets` | Every resource in one list, through Cloud Asset Inventory. Runs only when named |

How it behaves:

- A section whose API is not enabled prints a note and is skipped, because nothing of that
  kind can exist.
- An empty listing prints `(none)`.
- If a listing cannot be read, the script says which one, carries on with the rest and
  exits with status 1 at the end. Asking for `assets` without the Cloud Asset API, or for
  `bigquery` without the `bq` tool, counts as such a failure.
- A bad option or an unknown section name exits with status 2 before anything is listed.

Shortened example:

```text
Project: mikroteenus

== VM instances
NAME               ZONE             MACHINE_TYPE  STATUS   EXTERNAL_IP
experiment-go-k3s  europe-north1-b  e2-medium     RUNNING  <static IP>

== Disks
NAME                    ZONE             SIZE_GB  TYPE         ATTACHED_TO
experiment-go-k3s       europe-north1-b  20       pd-balanced  experiment-go-k3s
experiment-go-k3s-data  europe-north1-b  20       pd-balanced  experiment-go-k3s

== Firewall rules
NAME                       NETWORK            DIRECTION  SOURCES          ALLOW     TARGET_TAGS
experiment-go-k3s-http     experiment-go-k3s  INGRESS    0.0.0.0/0        tcp:80    experiment-go-k3s
experiment-go-k3s-iap-api  experiment-go-k3s  INGRESS    35.235.240.0/20  tcp:6443  experiment-go-k3s
experiment-go-k3s-iap-ssh  experiment-go-k3s  INGRESS    35.235.240.0/20  tcp:22    experiment-go-k3s

== GKE clusters
(none)

== BigQuery tables and views
energy.readings                          TABLE
energy.readings_current                  VIEW
```

### Everything in one list

Cloud Asset Inventory returns every resource of every type in one call, including types
the script has no section for. Its API is free but has to be enabled once:

```bash
gcloud services enable cloudasset.googleapis.com --project mikroteenus

make gcp-resources PROJECT_ID=mikroteenus only=assets
```

The raw command, if you want to filter it yourself:

```bash
gcloud asset search-all-resources --scope=projects/mikroteenus \
  --billing-project=mikroteenus --sort-by=assetType \
  --format='table(assetType, displayName, location)'

# only one type
gcloud asset search-all-resources --scope=projects/mikroteenus \
  --billing-project=mikroteenus --asset-types=compute.googleapis.com/Disk
```

`--billing-project` matters when your gcloud default project is a different one: without
it the call is counted against the default project, which may not have the API enabled.

### The same commands by hand

| What | Command |
| --- | --- |
| VM instances | `gcloud compute instances list --project mikroteenus` |
| Disks | `gcloud compute disks list --project mikroteenus` |
| Disk snapshots | `gcloud compute snapshots list --project mikroteenus` |
| External IP addresses | `gcloud compute addresses list --project mikroteenus` |
| VPC networks | `gcloud compute networks list --project mikroteenus` |
| Firewall rules | `gcloud compute firewall-rules list --project mikroteenus` |
| Load balancers | `gcloud compute forwarding-rules list --project mikroteenus` |
| GKE clusters | `gcloud container clusters list --project mikroteenus` |
| Cloud Run services | `gcloud run services list --project mikroteenus` |
| Cloud SQL instances | `gcloud sql instances list --project mikroteenus` |
| Pub/Sub topics | `gcloud pubsub topics list --project mikroteenus` |
| Pub/Sub subscriptions | `gcloud pubsub subscriptions list --project mikroteenus` |
| BigQuery datasets | `bq --project_id mikroteenus ls` |
| BigQuery tables in a dataset | `bq ls mikroteenus:energy` (add `--max_results 1000` beyond 50 tables) |
| Buckets | `gcloud storage buckets list --project mikroteenus` |
| Artifact Registry repositories | `gcloud artifacts repositories list --project mikroteenus` |
| Secret Manager entries | `gcloud secrets list --project mikroteenus` |
| Service accounts | `gcloud iam service-accounts list --project mikroteenus` |
| Enabled APIs | `gcloud services list --enabled --project mikroteenus` |

### What this repository manages

Terraform's state lists only what this repository created, which makes it the way to tell
"ours" from "something else in the project":

```bash
terraform -chdir=deploy/terraform/gcp state list
```

A resource that `make gcp-resources` shows and the state does not was created by hand or
by other work. No `make` teardown target removes it.

## In the console

Open <https://console.cloud.google.com> and choose **mikroteenus** in the project picker
at the top. The links below open the page with the project already selected. Menu names
move around between console versions; the search box at the top (press `/`) finds any page
by name.

### What costs money: Billing reports

1. Open the navigation menu, then **Billing**, then **Reports**
   ([link](https://console.cloud.google.com/billing/linkedaccount?project=mikroteenus), then
   **Reports** in the left menu).
2. In the filters on the right, set **Projects** to `mikroteenus`.
3. Set **Group by** to **SKU** for the finest detail, or **Service** for an overview.
4. Choose the time range, for example the current month.

This is the most reliable view of what is in use, because it shows what is being charged.
A resource that still appears here after a teardown was not removed. Charges can lag by up
to a day.

### What exists: Asset Inventory

1. Open the navigation menu, then **IAM & Admin**, then **Asset Inventory**
   ([link](https://console.cloud.google.com/iam-admin/asset-inventory/dashboard?project=mikroteenus)).
2. If asked, enable the Cloud Asset API. It is free.
3. Open the **Resource** tab. It lists every resource; filter by resource type or location
   on the left.

### One service at a time

| What | Menu path | Link |
| --- | --- | --- |
| VM instances | Compute Engine → VM instances | [open](https://console.cloud.google.com/compute/instances?project=mikroteenus) |
| Disks | Compute Engine → Disks | [open](https://console.cloud.google.com/compute/disks?project=mikroteenus) |
| Disk snapshots | Compute Engine → Snapshots | [open](https://console.cloud.google.com/compute/snapshots?project=mikroteenus) |
| External IP addresses | VPC network → IP addresses | [open](https://console.cloud.google.com/networking/addresses/list?project=mikroteenus) |
| VPC networks | VPC network → VPC networks | [open](https://console.cloud.google.com/networking/networks/list?project=mikroteenus) |
| Firewall rules | VPC network → Firewall | [open](https://console.cloud.google.com/net-security/firewall-manager/firewall-policies/list?project=mikroteenus) |
| Load balancers | Network Services → Load balancing | [open](https://console.cloud.google.com/net-services/loadbalancing/list/loadBalancers?project=mikroteenus) |
| GKE clusters | Kubernetes Engine → Clusters | [open](https://console.cloud.google.com/kubernetes/list/overview?project=mikroteenus) |
| Cloud Run services | Cloud Run → Services | [open](https://console.cloud.google.com/run?project=mikroteenus) |
| Cloud SQL instances | SQL | [open](https://console.cloud.google.com/sql/instances?project=mikroteenus) |
| Pub/Sub topics | Pub/Sub → Topics | [open](https://console.cloud.google.com/cloudpubsub/topic/list?project=mikroteenus) |
| Pub/Sub subscriptions | Pub/Sub → Subscriptions | [open](https://console.cloud.google.com/cloudpubsub/subscription/list?project=mikroteenus) |
| BigQuery datasets and tables | BigQuery → Studio, Explorer panel | [open](https://console.cloud.google.com/bigquery?project=mikroteenus) |
| Buckets | Cloud Storage → Buckets | [open](https://console.cloud.google.com/storage/browser?project=mikroteenus) |
| Artifact Registry repositories | Artifact Registry → Repositories | [open](https://console.cloud.google.com/artifacts?project=mikroteenus) |
| Secret Manager entries | Security → Secret Manager | [open](https://console.cloud.google.com/security/secret-manager?project=mikroteenus) |
| Service accounts | IAM & Admin → Service Accounts | [open](https://console.cloud.google.com/iam-admin/serviceaccounts?project=mikroteenus) |
| Enabled APIs | APIs & Services → Enabled APIs & services | [open](https://console.cloud.google.com/apis/dashboard?project=mikroteenus) |

To look inside the VM itself (pods, Postgres, Flux), the console does not help: k3s is not
a managed service. Use `kubectl` through `make k3s-tunnel`, as described in
[gcp-infrastructure.md](gcp-infrastructure.md#day-to-day).

## What should be there

The resources this deploy creates, with their names, are listed in
[gcp-infrastructure.md](gcp-infrastructure.md#resource-inventory). While the k3s host and
ingest are up, `make gcp-resources` should show all of them:

| Section | Expected |
| --- | --- |
| VM instances | `experiment-go-k3s` |
| Disks | `experiment-go-k3s` (boot) and `experiment-go-k3s-data` |
| External IP addresses | `experiment-go-k3s`, in use |
| VPC networks | `experiment-go-k3s`, next to Google's own `default` |
| Firewall rules | `experiment-go-k3s-http`, `-iap-api`, `-iap-ssh`, next to the four `default-allow-*` rules |
| Pub/Sub | Topics `energy-consumption` and `experiment-go-ingest-dlq`; subscriptions `experiment-go-ingest` and `experiment-go-ingest-dlq` |
| BigQuery | Dataset `energy` with `readings` and `readings_current` |
| Buckets | `mikroteenus-experiment-go-quarantine` |
| Artifact Registry | `containers` |
| Secret Manager | `experiment-go-k3s-db-password` |
| Service accounts | `experiment-go-k3s` and `experiment-go-ingest` |

After `make k3s-destroy` the VM, its boot disk, the IP, the `experiment-go-k3s` network and
its three firewall rules are gone and the rest stays. After `make k3s-teardown` only
`containers` and the enabled APIs remain from this repository.

The `default` network and its `default-allow-*` firewall rules are created by Google with
every project. Nothing from this deploy is attached to them.

## Snapshot of 2026-12-15

Taken with the script, every default section except `secrets`. Everything in the table above was
present; the Secret Manager entry was confirmed from Terraform's state instead of being
listed. The project also held resources that are not in this repository's Terraform state:

| Resource | What it is | Cost |
| --- | --- | --- |
| Cloud Run service `experiment-go`, `europe-north1` | Created on 2026-08-30 outside Terraform. It is scaled to zero and points at a Cloud SQL instance that no longer exists | None while idle |
| One bucket, one Artifact Registry repository (about 620 MB), two service accounts | Other work in the same project | A few cents a month for the stored images |
| Compute Engine default service account | Created by Google | None |

The leftover Cloud Run service matters for one thing: `make run-deploy` creates a service
with the same name, so it is expected to fail with "already exists" until the old one is
deleted or imported into Terraform
(see [deploy/terraform/gcp/README.md](../deploy/terraform/gcp/README.md)).

This snapshot goes stale. Run `make gcp-resources` for the current state.
