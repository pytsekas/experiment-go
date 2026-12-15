#!/usr/bin/env bash
# Lists the resources that exist in a GCP project, section by section.
# Read-only: it runs only list commands and never creates, changes or enables
# anything. Secret Manager is listed by name; values are never read.
#
# Usage:
#   deploy/scripts/gcp-resources.sh [-p PROJECT_ID] [section ...]
#   make gcp-resources [PROJECT_ID=...] [only="section ..."]
#
# The project comes from -p, else $PROJECT_ID, else the gcloud default.
# With no section named, every section except `assets` runs.
#
# Sections:
#   compute   VMs, disks, snapshots
#   network   external IPs, VPC networks, firewall rules, forwarding rules
#   k8s       GKE clusters
#   run       Cloud Run services
#   sql       Cloud SQL instances
#   pubsub    topics and subscriptions
#   bigquery  datasets and their tables
#   storage   Cloud Storage buckets
#   registry  Artifact Registry repositories
#   secrets   Secret Manager entries (names only)
#   iam       service accounts
#   apis      enabled service APIs
#   assets    every resource in one list, through Cloud Asset Inventory
#             (only when named; needs cloudasset.googleapis.com enabled)
set -uo pipefail

DEFAULT_SECTIONS="compute network k8s run sql pubsub bigquery storage registry secrets iam apis"
ALL_SECTIONS="$DEFAULT_SECTIONS assets"
# bq ls stops at 50 items unless told otherwise.
BQ_MAX=10000

usage() {
	# The comment block above, without the shebang and the leading "# ".
	sed -n '2,/^set /p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
}

project=""
while getopts ":p:h" opt; do
	case "$opt" in
	p) project=$OPTARG ;;
	h)
		usage
		exit 0
		;;
	*)
		echo "bad option: -$OPTARG" >&2
		usage >&2
		exit 2
		;;
	esac
done
shift $((OPTIND - 1))

sections=${*:-$DEFAULT_SECTIONS}
for section in $sections; do
	case " $ALL_SECTIONS " in
	*" $section "*) ;;
	*)
		echo "unknown section: $section (known: $ALL_SECTIONS)" >&2
		exit 2
		;;
	esac
done

command -v gcloud >/dev/null 2>&1 || {
	echo "gcloud not found: install the Google Cloud SDK first" >&2
	exit 1
}

# gcloud must never ask anything: a prompt (such as its offer to enable a
# disabled API) then takes its default answer, which is no.
export CLOUDSDK_CORE_DISABLE_PROMPTS=1

project=${project:-${PROJECT_ID:-$(gcloud config get-value project 2>/dev/null)}}
[ -n "$project" ] || {
	echo "no project: pass -p PROJECT_ID" >&2
	exit 2
}

errfile=$(mktemp)
trap 'rm -f "$errfile"' EXIT

# One call up front: a section whose API is off is skipped with a note instead
# of failing, and gcloud never gets the chance to offer enabling it.
enabled=$(gcloud services list --enabled --project "$project" --format='value(config.name)' 2>"$errfile") || {
	echo "cannot read project $project: $(head -1 "$errfile")" >&2
	exit 1
}

api_on() { grep -qxF -- "$1" <<<"$enabled"; }

failures=0

# list TITLE API COMMAND...
# Prints the command's output under a heading; "(none)" when it is empty.
# API may be empty to skip the enabled check.
list() {
	local title=$1 api=$2 out
	shift 2
	printf '\n== %s\n' "$title"
	if [ -n "$api" ] && ! api_on "$api"; then
		echo "(API $api is not enabled, so none can exist)"
		return 0
	fi
	if ! out=$("$@" 2>"$errfile" </dev/null); then
		echo "(failed: $(head -1 "$errfile"))"
		failures=$((failures + 1))
		return 0
	fi
	if [ -z "$out" ]; then
		echo "(none)"
	else
		printf '%s\n' "$out"
	fi
}

section_compute() {
	list "VM instances" compute.googleapis.com \
		gcloud compute instances list --project "$project" \
		--format='table(name, zone.basename(), machineType.basename(), status, networkInterfaces[0].accessConfigs[0].natIP:label=EXTERNAL_IP)'
	list "Disks" compute.googleapis.com \
		gcloud compute disks list --project "$project" \
		--format='table(name, zone.basename(), sizeGb, type.basename(), users.map().basename().list():label=ATTACHED_TO)'
	list "Disk snapshots" compute.googleapis.com \
		gcloud compute snapshots list --project "$project" \
		--format='table(name, diskSizeGb, sourceDisk.basename(), status)'
}

section_network() {
	list "External IP addresses" compute.googleapis.com \
		gcloud compute addresses list --project "$project" \
		--format='table(name, address, status, region.basename(), users.map().basename().list():label=USED_BY)'
	list "VPC networks" compute.googleapis.com \
		gcloud compute networks list --project "$project" \
		--format='table(name, x_gcloud_subnet_mode:label=SUBNET_MODE)'
	list "Firewall rules" compute.googleapis.com \
		gcloud compute firewall-rules list --project "$project" \
		--format='table(name, network.basename(), direction, sourceRanges.list():label=SOURCES, allowed[].map().firewall_rule().list():label=ALLOW, targetTags.list():label=TARGET_TAGS)'
	list "Forwarding rules (load balancers)" compute.googleapis.com \
		gcloud compute forwarding-rules list --project "$project" \
		--format='table(name, region.basename(), IPAddress, target.basename())'
}

section_k8s() {
	list "GKE clusters" container.googleapis.com \
		gcloud container clusters list --project "$project" \
		--format='table(name, location, currentNodeCount:label=NODES, status)'
}

section_run() {
	list "Cloud Run services" run.googleapis.com \
		gcloud run services list --project "$project" \
		--format='table(metadata.name:label=SERVICE, region, status.url:label=URL)'
}

section_sql() {
	list "Cloud SQL instances" sqladmin.googleapis.com \
		gcloud sql instances list --project "$project" \
		--format='table(name, databaseVersion, region, settings.tier, state)'
}

section_pubsub() {
	list "Pub/Sub topics" pubsub.googleapis.com \
		gcloud pubsub topics list --project "$project" \
		--format='table(name.basename():label=TOPIC)'
	list "Pub/Sub subscriptions" pubsub.googleapis.com \
		gcloud pubsub subscriptions list --project "$project" \
		--format='table(name.basename():label=SUBSCRIPTION, topic.basename(), ackDeadlineSeconds:label=ACK_DEADLINE_S)'
}

# bq prints nothing for `ls --format=csv`, so the sparse table is parsed:
# two header lines, then one row per item with the id in the first column.
bigquery_datasets() {
	bq --headless --project_id "$project" ls --format=sparse --max_results="$BQ_MAX" |
		awk 'NR > 2 && NF { print $1 }'
}

# Tables and views of every dataset, as "dataset.table  TYPE".
bigquery_tables() {
	local datasets dataset
	datasets=$(bigquery_datasets) || return 1
	for dataset in $datasets; do
		bq --headless --project_id "$project" ls --format=sparse --max_results="$BQ_MAX" "$project:$dataset" |
			awk -v d="$dataset" 'NR > 2 && NF { printf "%-40s %s\n", d "." $1, $2 }' || return 1
	done
}

section_bigquery() {
	if ! command -v bq >/dev/null 2>&1; then
		printf '\n== BigQuery\n(bq not found: install the gcloud bq component)\n'
		failures=$((failures + 1))
		return 0
	fi
	list "BigQuery datasets" bigquery.googleapis.com bigquery_datasets
	list "BigQuery tables and views" bigquery.googleapis.com bigquery_tables
}

section_storage() {
	list "Cloud Storage buckets" "" \
		gcloud storage buckets list --project "$project" \
		--format='table(name, location, default_storage_class:label=STORAGE_CLASS)'
}

section_registry() {
	list "Artifact Registry repositories" artifactregistry.googleapis.com \
		gcloud artifacts repositories list --project "$project" \
		--format='table(name.basename():label=REPOSITORY, format, name.segment(3):label=LOCATION, sizeBytes.size():label=SIZE)'
}

section_secrets() {
	list "Secret Manager (names only)" secretmanager.googleapis.com \
		gcloud secrets list --project "$project" \
		--format='table(name.basename():label=NAME, createTime.date("%Y-%m-%d"):label=CREATED)'
}

section_iam() {
	list "Service accounts" iam.googleapis.com \
		gcloud iam service-accounts list --project "$project" \
		--format='table(email, displayName, disabled)'
}

section_apis() {
	printf '\n== Enabled APIs\n%s\n' "$enabled"
}

section_assets() {
	if ! api_on cloudasset.googleapis.com; then
		printf '\n== Every resource (Cloud Asset Inventory)\n'
		echo "(API cloudasset.googleapis.com is not enabled. It is free; enable it once with:"
		echo "   gcloud services enable cloudasset.googleapis.com --project $project)"
		failures=$((failures + 1))
		return 0
	fi
	# --billing-project: the API call is otherwise counted against the gcloud
	# default project, which may be a different one without this API.
	list "Every resource (Cloud Asset Inventory)" "" \
		gcloud asset search-all-resources --scope="projects/$project" \
		--billing-project "$project" --sort-by=assetType \
		--format='table(assetType, displayName, location)'
}

echo "Project: $project"
for section in $sections; do
	"section_$section"
done

echo
if [ "$failures" -gt 0 ]; then
	echo "$failures listing(s) could not be read; see the notes above."
	exit 1
fi
echo "Done. What these cost: Billing > Reports in the console, grouped by SKU."
