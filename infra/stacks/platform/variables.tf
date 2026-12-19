variable "env" {
  type = string
}

variable "zones" {
  description = "Zones with a node pool, one pool each."
  type        = list(string)
  default     = ["nl-ams-1", "nl-ams-2", "nl-ams-3"]
}

variable "lb_zone" {
  description = "Zone of the load balancer and its reserved IPs; independent of the node zones, so changing those keeps the IPs."
  type        = string
  default     = "nl-ams-1"
}

variable "private_network_cidr" {
  type    = string
  default = "172.16.0.0/22"
}

variable "kubernetes_version" {
  type = string
}

variable "control_plane_type" {
  type    = string
  default = "kapsule"
}

variable "node_type" {
  type    = string
  default = "BASIC3-X2C-8G"
}

variable "node_type_overrides" {
  description = "Node type per zone where node_type is not offered (zone => type)."
  type        = map(string)
  default     = {}
}

variable "pool_min_size" {
  type    = number
  default = 1
}

variable "pool_max_size" {
  type    = number
  default = 2
}

variable "postgres_node_type" {
  type    = string
  default = "DB-PLAY2-NANO"
}

variable "postgres_ha" {
  type    = bool
  default = false
}

variable "postgres_read_replica" {
  type    = bool
  default = false
}

variable "postgres_volume_size_in_gb" {
  type    = number
  default = 20
}

variable "dns_zone" {
  description = "The environment's domain; must exist as a zone in the project's Scaleway DNS."
  type        = string
}

variable "tem_domain" {
  type    = bool
  default = false
}

variable "protect_secrets" {
  type    = bool
  default = true
}

variable "llm_api_key" {
  type      = string
  sensitive = true
  ephemeral = true
}

variable "llm_api_key_version" {
  description = "Increase to write a new llm_api_key."
  type        = number
  default     = 1
}
