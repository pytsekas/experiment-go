output "image_base" {
  description = "Image path without a tag (the Makefile appends :VERSION)"
  value       = "${module.registry.repository_url}/${var.name}"
}

output "db_host" {
  description = "Cloud SQL connection name PROJECT:REGION:INSTANCE (null until create_db)"
  value       = var.create_db ? module.database[0].connection_name : null
}

output "db_password_secret" {
  description = "Secret Manager secret id holding the database password (null until create_db)"
  value       = var.create_db ? module.database[0].password_secret_id : null
}

output "serverless_url" {
  description = "Cloud Run URL (null until image is set)"
  value       = var.image != "" ? module.serverless[0].url : null
}

output "k8s_cluster_name" {
  value = var.create_k8s ? module.kubernetes[0].cluster_name : null
}

output "k8s_credentials_command" {
  value = var.create_k8s ? "gcloud container clusters get-credentials ${module.kubernetes[0].cluster_name} --zone=${var.zone} --project=${var.project_id}" : null
}

output "ingest_subscription" {
  description = "Pull subscription the ingest worker reads (empty until create_ingest)"
  value       = var.create_ingest ? module.messaging[0].subscription : ""
}

output "readings_view" {
  description = "Deduplicating BigQuery view to query (empty until create_ingest)"
  value       = var.create_ingest ? "${var.project_id}.${module.warehouse[0].dataset_id}.${module.warehouse[0].view_id}" : ""
}

output "k3s_ip" {
  description = "Static external IP of the k3s VM (null until create_k3s)"
  value       = var.create_k3s_data && var.create_k3s ? module.k3s[0].ip : null

  # Lives here, not in the module: without create_k3s_data the module does not
  # exist, so nothing inside it could catch the mistake.
  precondition {
    condition     = !var.create_k3s || var.create_k3s_data
    error_message = "create_k3s = true needs create_k3s_data = true: the VM mounts the data disk and reads the database password that the data layer creates."
  }
}

output "k3s_vm" {
  description = "Name of the k3s VM (null until create_k3s)"
  value       = var.create_k3s_data && var.create_k3s ? module.k3s[0].vm_name : null
}

output "k3s_zone" {
  description = "Zone of the k3s VM and its data disk (null until create_k3s_data)"
  value       = var.create_k3s_data ? module.k3s[0].zone : null
}

output "k3s_vm_service_account" {
  description = "Service account the k3s VM runs as (null until create_k3s_data)"
  value       = var.create_k3s_data ? module.k3s[0].vm_service_account : null
}

output "k3s_db_password_secret" {
  description = "Secret Manager secret id holding the k3s Postgres password, never the value (null until create_k3s_data)"
  value       = var.create_k3s_data ? module.k3s[0].db_password_secret : null
}
