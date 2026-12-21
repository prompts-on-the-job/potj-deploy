variable "env" {
  description = "Selects environments/<env>/{gateway,idm,app}.yaml and municipalities/<env>/municipalities.yaml."
  type        = string
}

variable "namespace" {
  type    = string
  default = "potj"
}

variable "project_id" {
  description = "Also the TEM SMTP user name."
  type        = string
}

variable "domain" {
  type = string
}

variable "kikos_image_tag" {
  description = "Immutable tag of the server, assets and embeddings images (same release)."
  type        = string
}

variable "mcp_image_tag" {
  description = "gomcp tag tested with kikos_image_tag."
  type        = string
}

variable "postgres" {
  type = object({
    host         = string
    port         = number
    replica_host = string
  })
}

variable "private_network_cidr" {
  type = string
}

variable "smtp_host" {
  type = string
}

variable "kubeconfig_file" {
  type      = string
  sensitive = true
}
