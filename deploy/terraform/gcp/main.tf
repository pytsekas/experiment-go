provider "google" {
  project = var.project_id
  region  = var.region
  zone    = var.zone
}

module "registry" {
  source = "./modules/registry"

  project_id    = var.project_id
  region        = var.region
  repository_id = var.registry_repo
}

module "database" {
  count  = var.create_db ? 1 : 0
  source = "./modules/database"

  region         = var.region
  name           = var.name
  db_name        = var.db_name
  db_user        = var.db_user
  engine_version = var.db_engine_version

  depends_on = [module.registry]
}

# The connection string handed to the serverless platform. Lives in the root
# because Terraform cannot for_each over sensitive values inside a module.
resource "google_secret_manager_secret" "database_url" {
  count = var.image != "" ? 1 : 0

  secret_id = "${var.name}-database-url"

  replication {
    auto {}
  }

  depends_on = [module.registry]
}

resource "google_secret_manager_secret_version" "database_url" {
  count = var.image != "" ? 1 : 0

  secret      = google_secret_manager_secret.database_url[0].id
  secret_data = local.database_url
}

module "serverless" {
  count  = var.image != "" ? 1 : 0
  source = "./modules/serverless"

  project_id               = var.project_id
  region                   = var.region
  name                     = var.name
  image                    = var.image
  container_port           = var.container_port
  health_check_path        = var.health_check_path
  env                      = local.app_env
  secret_env               = local.serverless_secret_env
  cloudsql_connection_name = local.db_connection_name
  min_instances            = var.serverless_min_instances
  max_instances            = var.serverless_max_instances
  cpu                      = var.serverless_cpu
  memory                   = var.serverless_memory

  depends_on = [module.registry, google_secret_manager_secret_version.database_url]
}

module "kubernetes" {
  count  = var.create_k8s ? 1 : 0
  source = "./modules/kubernetes"

  project_id          = var.project_id
  zone                = var.zone
  name                = var.name
  node_count          = var.k8s_node_count
  node_type           = var.k8s_node_type
  k8s_namespace       = var.k8s_namespace
  k8s_service_account = var.k8s_service_account

  depends_on = [module.registry]
}

# ----------------------------------------------------------------- ingest
# Everything below is behind create_ingest, so the existing deployment plans
# clean while the toggle is off. Ingest itself runs outside Terraform's reach
# (k3s) and pulls from the subscription as google_service_account.ingest.

resource "google_service_account" "ingest" {
  count        = var.create_ingest ? 1 : 0
  account_id   = "${var.name}-ingest"
  display_name = "Consumption ingest service"
}

resource "google_storage_bucket" "quarantine" {
  count                       = var.create_ingest ? 1 : 0
  name                        = "${var.project_id}-${var.name}-quarantine"
  location                    = var.region
  force_destroy               = var.ingest_allow_destroy
  uniform_bucket_level_access = true

  # A persistent upstream defect must not accumulate cost forever.
  lifecycle_rule {
    condition {
      age = 90
    }
    action {
      type = "Delete"
    }
  }
}

resource "google_storage_bucket_iam_member" "ingest_writer" {
  count  = var.create_ingest ? 1 : 0
  bucket = google_storage_bucket.quarantine[0].name
  role   = "roles/storage.objectCreator"
  member = "serviceAccount:${google_service_account.ingest[0].email}"
}

module "warehouse" {
  count  = var.create_ingest ? 1 : 0
  source = "./modules/warehouse"

  project_id             = var.project_id
  region                 = var.region
  name                   = var.name
  writer_service_account = google_service_account.ingest[0].email
  allow_destroy          = var.ingest_allow_destroy

  depends_on = [module.registry]
}

module "messaging" {
  count  = var.create_ingest ? 1 : 0
  source = "./modules/messaging"

  project_id    = var.project_id
  name          = var.name
  topic_name    = var.ingest_topic
  topic_project = var.ingest_topic_project
  create_topic  = var.ingest_create_topic
}

# The identity the ingest worker pulls with, wherever it runs.
resource "google_pubsub_subscription_iam_member" "ingest_subscriber" {
  count        = var.create_ingest ? 1 : 0
  subscription = module.messaging[0].subscription
  role         = "roles/pubsub.subscriber"
  member       = "serviceAccount:${google_service_account.ingest[0].email}"
}

# ---------------------------------------------------------------- k3s host
# Two toggles: create_k3s_data keeps the data disk, the password and the VM's
# service account; create_k3s adds the VM on top. Turning only create_k3s off
# (or replacing the VM) leaves the data in place.

module "k3s" {
  count  = var.create_k3s_data ? 1 : 0
  source = "./modules/k3s"

  project_id   = var.project_id
  region       = var.region
  zone         = var.zone
  name         = var.name
  namespace    = var.k8s_namespace
  create_vm    = var.create_k3s
  machine_type = var.k3s_machine_type
  spot         = var.k3s_spot
  k3s_version  = var.k3s_version
  data_disk_gb = var.k3s_data_disk_gb

  depends_on = [module.registry]
}

# Ingest runs on the k3s host as the VM's own service account, so that account
# gets the same grants as google_service_account.ingest. Only when both exist.

resource "google_bigquery_dataset_iam_member" "k3s_warehouse_writer" {
  count      = var.create_k3s_data && var.create_ingest ? 1 : 0
  dataset_id = module.warehouse[0].dataset_id
  role       = "roles/bigquery.dataEditor" # the role modules/warehouse grants its writer
  member     = "serviceAccount:${module.k3s[0].vm_service_account}"
}

resource "google_storage_bucket_iam_member" "k3s_quarantine_writer" {
  count  = var.create_k3s_data && var.create_ingest ? 1 : 0
  bucket = google_storage_bucket.quarantine[0].name
  role   = "roles/storage.objectCreator"
  member = "serviceAccount:${module.k3s[0].vm_service_account}"
}

resource "google_pubsub_subscription_iam_member" "k3s_ingest_subscriber" {
  count        = var.create_k3s_data && var.create_ingest ? 1 : 0
  subscription = module.messaging[0].subscription
  role         = "roles/pubsub.subscriber"
  member       = "serviceAccount:${module.k3s[0].vm_service_account}"
}
