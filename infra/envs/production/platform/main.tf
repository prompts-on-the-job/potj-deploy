terraform {
  required_providers {
    scaleway = { source = "scaleway/scaleway", version = "~> 2.94" }
    random   = { source = "hashicorp/random", version = "~> 3.7" }
  }
}

variable "project_id" {
  type = string
}

variable "llm_api_key" {
  description = "TF_VAR_llm_api_key; write-only, never stored in the state."
  type        = string
  sensitive   = true
  ephemeral   = true
}

variable "llm_api_key_version" {
  type    = number
  default = 1
}

variable "settings" {
  description = "Everything else for stacks/platform (see its variables.tf)."
  type        = any
  default     = {}
}

provider "scaleway" {
  project_id = var.project_id
  region     = "nl-ams"
  zone       = "nl-ams-1"
}

module "platform" {
  source = "../../../stacks/platform"

  env                = "production"
  kubernetes_version = var.settings.kubernetes_version
  control_plane_type = try(var.settings.control_plane_type, "kapsule")
  node_type          = try(var.settings.node_type, "BASIC3-X2C-8G")
  # BASIC3 is not offered in nl-ams-3 (checked 2026-12-04:
  # scw instance server-type list zone=nl-ams-3).
  node_type_overrides        = try(var.settings.node_type_overrides, { "nl-ams-3" = "POP2-2C-8G" })
  zones                      = try(var.settings.zones, ["nl-ams-1", "nl-ams-2", "nl-ams-3"])
  lb_zone                    = try(var.settings.lb_zone, "nl-ams-1")
  pool_min_size              = try(var.settings.pool_min_size, 1)
  pool_max_size              = try(var.settings.pool_max_size, 2)
  postgres_node_type         = try(var.settings.postgres_node_type, "DB-PLAY2-NANO")
  postgres_ha                = try(var.settings.postgres_ha, false)
  postgres_read_replica      = try(var.settings.postgres_read_replica, false)
  postgres_volume_size_in_gb = try(var.settings.postgres_volume_size_in_gb, 20)
  dns_zone                   = var.settings.dns_zone
  tem_domain                 = try(var.settings.tem_domain, false)
  protect_secrets            = try(var.settings.protect_secrets, true)
  llm_api_key                = var.llm_api_key
  llm_api_key_version        = var.llm_api_key_version
}

output "project_id" {
  value = var.project_id
}

output "kubeconfig" {
  sensitive = true
  value     = module.platform.kubeconfig
}

output "kubeconfig_file" {
  sensitive = true
  value     = module.platform.kubeconfig_file
}

output "domain" {
  value = module.platform.domain
}

output "lb_ip_ids" {
  value = module.platform.lb_ip_ids
}

output "lb_zone" {
  value = module.platform.lb_zone
}

output "smtp_host" {
  value = module.platform.smtp_host
}

output "registry_endpoint" {
  value = module.platform.registry_endpoint
}

output "private_network_cidr" {
  value = module.platform.private_network_cidr
}

output "postgres" {
  value = module.platform.postgres
}

output "metrics_push_url" {
  value = module.platform.metrics_push_url
}

output "logs_push_url" {
  value = module.platform.logs_push_url
}
