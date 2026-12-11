output "ip" {
  description = "Static external IP of the VM (null without create_vm)"
  value       = one(google_compute_address.this[*].address)
}

output "vm_name" {
  description = "VM name (null without create_vm)"
  value       = one(google_compute_instance.this[*].name)
}

output "zone" {
  description = "Zone of the VM and the data disk"
  value       = var.zone
}

output "vm_service_account" {
  description = "Email of the service account the VM runs as"
  value       = google_service_account.vm.email
}

output "db_password_secret" {
  description = "Secret Manager secret id holding the Postgres password (the id, never the value)"
  value       = google_secret_manager_secret.db_password.secret_id
}
