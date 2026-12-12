# ---------------------------------------------------------------- shared contract
# These names and meanings are identical in deploy/terraform/aws.

variable "name" {
  description = "Application name, prefix for every resource"
  type        = string
  default     = "experiment-go"
}

variable "region" {
  description = "Region for regional resources"
  type        = string
  default     = "europe-north1"
}

variable "image" {
  description = "Full container image reference. Empty means no serverless service. Set by make run-deploy via serverless.auto.tfvars"
  type        = string
  default     = ""
}

variable "container_port" {
  description = "Port the container listens on"
  type        = number
  default     = 8080
}

variable "health_check_path" {
  description = "HTTP path the platform probes"
  type        = string
  default     = "/healthz"
}

variable "env" {
  description = "Extra plain environment variables, merged over the app defaults in locals.tf"
  type        = map(string)
  default     = {}
}

variable "create_db" {
  description = "Create the managed Postgres. Set by make sql-create via db.auto.tfvars"
  type        = bool
  default     = false
}

variable "db_name" {
  type    = string
  default = "experiment"
}

variable "db_user" {
  type    = string
  default = "app"
}

variable "db_engine_version" {
  description = "Postgres major version"
  type        = string
  default     = "17"
}

variable "create_k8s" {
  description = "Create the Kubernetes cluster. Set by make gke-create via k8s.auto.tfvars"
  type        = bool
  default     = false
}

variable "k8s_namespace" {
  description = "Namespace of the app (must match deploy/k8s)"
  type        = string
  default     = "experiment-go"
}

variable "k8s_service_account" {
  description = "Kubernetes ServiceAccount of the app (must match deploy/k8s)"
  type        = string
  default     = "experiment-go"
}

variable "k8s_node_count" {
  type    = number
  default = 2
}

variable "k8s_node_type" {
  description = "Node machine type (cloud-specific value)"
  type        = string
  default     = "e2-standard-2"
}

variable "serverless_min_instances" {
  type    = number
  default = 0
}

variable "serverless_max_instances" {
  type    = number
  default = 5
}

variable "serverless_cpu" {
  description = "Cloud Run CPU limit"
  type        = string
  default     = "1"
}

variable "serverless_memory" {
  description = "Cloud Run memory limit"
  type        = string
  default     = "512Mi"
}

# ---------------------------------------------------------------- GCP only

variable "project_id" {
  description = "GCP project ID"
  type        = string
}

variable "zone" {
  description = "Zone for zonal resources (GKE)"
  type        = string
  default     = "europe-north1-b"
}

variable "registry_repo" {
  description = "Artifact Registry repository id"
  type        = string
  default     = "containers"
}

# ---------------------------------------------------------------- ingest

variable "create_ingest" {
  description = "Create the ingest identity, its Pub/Sub pull subscription, the quarantine bucket and the BigQuery warehouse"
  type        = bool
  default     = false
}

variable "ingest_allow_destroy" {
  description = "Set true only to tear the ingest layer down; deletes BigQuery data and quarantined payloads"
  type        = bool
  default     = false
}

variable "ingest_topic" {
  description = "Topic carrying the consumption documents"
  type        = string
  default     = "energy-consumption"
}

variable "ingest_create_topic" {
  description = "Create the topic instead of referencing one another system owns"
  type        = bool
  default     = true
}

variable "ingest_topic_project" {
  description = "GCP project that owns the upstream topic, when another system publishes it in a different project; empty uses project_id"
  type        = string
  default     = ""
}

# ---------------------------------------------------------------- k3s host

variable "create_k3s_data" {
  description = "Create the k3s data layer: Postgres data disk, its password in Secret Manager and the VM service account. Outlives the VM"
  type        = bool
  default     = false
}

variable "create_k3s" {
  description = "Create the k3s VM layer: its own VPC, VM, static IP and firewall rules. Needs create_k3s_data"
  type        = bool
  default     = false
}

variable "k3s_machine_type" {
  description = "Machine type of the k3s VM"
  type        = string
  default     = "e2-medium"
}

variable "k3s_spot" {
  description = "Run the k3s VM as Spot instead of on-demand"
  type        = bool
  default     = false
}

variable "k3s_version" {
  description = "Exact k3s release installed on a fresh boot disk (a change applies to the next new VM, not the running one)"
  type        = string
  default     = "v1.37.3+k3s1"
}

variable "k3s_data_disk_gb" {
  description = "Size of the k3s Postgres data disk in GB. Can only grow: a smaller value replaces the disk and loses the data"
  type        = number
  default     = 20
}
