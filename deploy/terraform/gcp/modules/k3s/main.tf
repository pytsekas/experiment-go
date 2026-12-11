# A self-managed k3s host on one Compute Engine VM, in two layers.
#
# Data layer (always, while the module exists): the Postgres data disk, the
# database password and the VM's service account. It outlives the VM, so the VM
# can be replaced or destroyed and a new one finds the same data and password.
# No prevent_destroy: the separate root toggle create_k3s_data is what protects it.
#
# VM layer (create_vm): its own VPC, static IP, the VM and its firewall rules.
# The boot disk holds the OS and k3s state and is disposable.

locals {
  vm_name     = "${var.name}-k3s"
  network_tag = "${var.name}-k3s"
  # Device name the startup script finds the data disk by:
  # /dev/disk/by-id/google-<device_name>.
  data_device_name = "k3s-data"
  # IAP TCP forwarding connects from this range; SSH and the API server are
  # reachable only through an IAP tunnel.
  iap_range = "35.235.240.0/20"
}

# ------------------------------------------------------------------ data layer

resource "google_compute_disk" "data" {
  name = "${var.name}-k3s-data"
  type = "pd-balanced"
  zone = var.zone
  size = var.data_disk_gb
}

resource "google_service_account" "vm" {
  account_id   = local.vm_name
  display_name = "k3s host VM"
}

# Generated once, stored in Secret Manager, never written to a tfvars file.
resource "random_password" "db" {
  length  = 32
  special = false # keeps the value safe inside a URL
}

resource "google_secret_manager_secret" "db_password" {
  secret_id = "${var.name}-k3s-db-password"

  replication {
    auto {}
  }
}

resource "google_secret_manager_secret_version" "db_password" {
  secret      = google_secret_manager_secret.db_password.id
  secret_data = random_password.db.result
}

# The VM reads this one secret and nothing else in Secret Manager.
resource "google_secret_manager_secret_iam_member" "vm_accessor" {
  secret_id = google_secret_manager_secret.db_password.id
  role      = "roles/secretmanager.secretAccessor"
  member    = "serviceAccount:${google_service_account.vm.email}"
}

# The guest agent ships the startup script's output to Cloud Logging.
resource "google_project_iam_member" "vm_log_writer" {
  project = var.project_id
  role    = "roles/logging.logWriter"
  member  = "serviceAccount:${google_service_account.vm.email}"
}

# -------------------------------------------------------------------- VM layer

# A VPC of its own: the project's `default` network carries default-allow-ssh
# (and -rdp, -icmp, -internal) from 0.0.0.0/0 with no target tags, which would
# apply to this VM. Here the only rules are the three below. The data disk
# does not depend on the network, so create_k3s off removes it with the VM.
resource "google_compute_network" "this" {
  count                   = var.create_vm ? 1 : 0
  name                    = local.vm_name
  auto_create_subnetworks = false
}

resource "google_compute_subnetwork" "this" {
  count         = var.create_vm ? 1 : 0
  name          = local.vm_name
  region        = var.region
  network       = google_compute_network.this[0].id
  ip_cidr_range = "10.20.0.0/24"
}

resource "google_compute_address" "this" {
  count  = var.create_vm ? 1 : 0
  name   = local.vm_name
  region = var.region
}

resource "google_compute_instance" "this" {
  count        = var.create_vm ? 1 : 0
  name         = local.vm_name
  zone         = var.zone
  machine_type = var.machine_type
  tags         = [local.network_tag]

  # A machine type change stops and starts the VM instead of failing.
  allow_stopping_for_update = true

  boot_disk {
    initialize_params {
      image = "debian-cloud/debian-12"
      size  = 20
      type  = "pd-balanced"
    }
  }

  # Not auto-deleted with the VM: destroying or replacing the instance
  # detaches the disk and leaves it in place.
  attached_disk {
    source      = google_compute_disk.data.self_link
    device_name = local.data_device_name
    mode        = "READ_WRITE"
  }

  network_interface {
    subnetwork = google_compute_subnetwork.this[0].id
    access_config {
      nat_ip = google_compute_address.this[0].address
    }
  }

  scheduling {
    provisioning_model          = var.spot ? "SPOT" : "STANDARD"
    preemptible                 = var.spot
    automatic_restart           = !var.spot
    on_host_maintenance         = var.spot ? "TERMINATE" : "MIGRATE"
    instance_termination_action = var.spot ? "STOP" : null
  }

  service_account {
    email  = google_service_account.vm.email
    scopes = ["cloud-platform"]
  }

  # The startup-script metadata key rather than metadata_startup_script: a
  # script change updates the running VM in place instead of replacing it.
  # The script runs on every boot and is idempotent.
  metadata = {
    startup-script = templatefile("${path.module}/startup.sh.tftpl", {
      k3s_version    = var.k3s_version
      static_ip      = google_compute_address.this[0].address
      project_id     = var.project_id
      secret_id      = google_secret_manager_secret.db_password.secret_id
      namespace      = var.namespace
      db_secret_name = "${var.name}-db"
      device_name    = local.data_device_name
    })
  }

  # The first boot reads the password; the grant and the value must exist.
  depends_on = [
    google_secret_manager_secret_version.db_password,
    google_secret_manager_secret_iam_member.vm_accessor,
  ]
}

resource "google_compute_firewall" "http" {
  count   = var.create_vm ? 1 : 0
  name    = "${var.name}-k3s-http"
  network = google_compute_network.this[0].id

  allow {
    protocol = "tcp"
    ports    = ["80"]
  }

  source_ranges = ["0.0.0.0/0"]
  target_tags   = [local.network_tag]
}

resource "google_compute_firewall" "iap_ssh" {
  count   = var.create_vm ? 1 : 0
  name    = "${var.name}-k3s-iap-ssh"
  network = google_compute_network.this[0].id

  allow {
    protocol = "tcp"
    ports    = ["22"]
  }

  source_ranges = [local.iap_range]
  target_tags   = [local.network_tag]
}

# The Kubernetes API is never open to the internet; kubectl goes through IAP.
resource "google_compute_firewall" "iap_api" {
  count   = var.create_vm ? 1 : 0
  name    = "${var.name}-k3s-iap-api"
  network = google_compute_network.this[0].id

  allow {
    protocol = "tcp"
    ports    = ["6443"]
  }

  source_ranges = [local.iap_range]
  target_tags   = [local.network_tag]
}
