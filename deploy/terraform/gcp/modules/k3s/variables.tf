variable "project_id" {
  description = "GCP project; the startup script reads the password from its Secret Manager"
  type        = string
}

variable "region" {
  description = "Region of the static IP"
  type        = string
}

variable "zone" {
  description = "Zone of the VM and its data disk (a disk attaches only within its zone)"
  type        = string
}

variable "name" {
  description = "Application name; prefixes the resources"
  type        = string
}

variable "namespace" {
  description = "Kubernetes namespace the startup script creates the database Secret in (must match deploy/k8s)"
  type        = string
}

variable "create_vm" {
  description = "Create the VM layer (VPC, static IP, VM, firewall). Off keeps only the data layer: disk, password, service account"
  type        = bool
}

variable "machine_type" {
  description = "VM machine type"
  type        = string
}

variable "spot" {
  description = "Run the VM as Spot (cheaper, can be stopped by GCP at any time)"
  type        = bool
}

variable "k3s_version" {
  description = "Exact k3s release the startup script installs on a fresh boot disk"
  type        = string
}

variable "data_disk_gb" {
  description = "Size of the persistent data disk holding Postgres. Can only grow: a smaller value replaces the disk and loses the data"
  type        = number
}
