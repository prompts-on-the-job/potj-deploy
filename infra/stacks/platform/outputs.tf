output "kubeconfig" {
  sensitive = true
  value     = module.kapsule.kubeconfig
}

output "kubeconfig_file" {
  sensitive = true
  value     = module.kapsule.kubeconfig_file
}

output "domain" {
  value = module.edge.domain
}

output "lb_ip_ids" {
  value = module.edge.lb_ip_ids
}

output "lb_zone" {
  value = var.lb_zone
}

output "smtp_host" {
  value = module.edge.smtp_host
}

output "private_network_cidr" {
  value = var.private_network_cidr
}

output "postgres" {
  value = {
    host         = module.postgres.host
    port         = module.postgres.port
    replica_host = module.postgres.replica_host
  }
}

output "secret_names" {
  value = setunion(module.secrets.names, [scaleway_secret.llm.name])
}

output "metrics_push_url" {
  value = scaleway_cockpit_source.metrics.push_url
}

output "logs_push_url" {
  value = scaleway_cockpit_source.logs.push_url
}
