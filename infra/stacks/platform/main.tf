# The platform stage (docs/scaleway.md §2): every Scaleway resource of one
# environment. Providers are configured by the caller (infra/envs/<env>/platform).

terraform {
  required_providers {
    scaleway = { source = "scaleway/scaleway" }
    random   = { source = "hashicorp/random" }
  }
}

locals {
  name = "potj-${var.env}"
}

module "network" {
  source = "../../modules/network"
  name   = local.name
  cidr   = var.private_network_cidr
}

module "kapsule" {
  source              = "../../modules/kapsule"
  name                = local.name
  kubernetes_version  = var.kubernetes_version
  control_plane_type  = var.control_plane_type
  private_network_id  = module.network.private_network_id
  zones               = var.zones
  node_type           = var.node_type
  node_type_overrides = var.node_type_overrides
  pool_min_size       = var.pool_min_size
  pool_max_size       = var.pool_max_size
}

module "postgres" {
  source             = "../../modules/postgres"
  name               = local.name
  node_type          = var.postgres_node_type
  ha                 = var.postgres_ha
  read_replica       = var.postgres_read_replica
  volume_size_in_gb  = var.postgres_volume_size_in_gb
  private_network_id = module.network.private_network_id
}

module "edge" {
  source     = "../../modules/edge"
  dns_zone   = var.dns_zone
  lb_zone    = var.lb_zone
  tem_domain = var.tem_domain
}

resource "scaleway_registry_namespace" "images" {
  name      = local.name
  is_public = false
}

# --- Cockpit: the metrics and logs Alloy pushes (stacks/addons) ------------------------

resource "scaleway_cockpit_source" "metrics" {
  name           = "${local.name}-metrics"
  type           = "metrics"
  retention_days = 31 # Cockpit's default; longer costs extra
}

# Deprecated by the provider in favour of IAM keys, but IAM has no permission
# set that can only push: the key would need ObservabilityFullAccess, which
# can also delete data sources and alerts. Replace this once there is one
# (scaleway/terraform-provider-scaleway issue 4732).
resource "scaleway_cockpit_token" "push" {
  name = "${local.name}-push-metrics"
  scopes {
    write_metrics = true
    write_logs    = false
  }
}

resource "scaleway_cockpit_source" "logs" {
  name           = "${local.name}-logs"
  type           = "logs"
  retention_days = 7 # Cockpit's default; longer costs extra
}

# A token of its own, so that each can be replaced without the other.
resource "scaleway_cockpit_token" "push_logs" {
  name = "${local.name}-push-logs"
  scopes {
    write_metrics = false
    write_logs    = true
  }
}

# --- Generated secrets -------------------------------------------------------

resource "random_password" "generated" {
  for_each = toset([
    "kik_secret_key", "kik_os_secret_key", "kik_admin_password",
    "valkey", "keycloak_bootstrap_admin", "keycloak_bootstrap_service",
    "web_oidc_client_secret",
  ])
  length  = 50
  special = false
}

locals {
  pw = { for k, v in random_password.generated : k => v.result }
  db = module.postgres.credentials

  secrets = {
    "potj-web" = jsonencode({
      KIK_SECRET_KEY     = local.pw.kik_secret_key
      KIK_ADMIN_PASSWORD = local.pw.kik_admin_password
    })
    # Separate and protected: losing it makes stored OIDC credentials unreadable.
    "potj-os-secret-key"              = local.pw.kik_os_secret_key
    "potj-valkey"                     = jsonencode({ password = local.pw.valkey })
    "potj-web-oidc"                   = jsonencode({ clientSecret = local.pw.web_oidc_client_secret })
    "potj-keycloak-bootstrap-admin"   = jsonencode({ username = "bootstrap-admin", password = local.pw.keycloak_bootstrap_admin })
    "potj-keycloak-bootstrap-service" = jsonencode({ "client-id" = "bootstrap-service", "client-secret" = local.pw.keycloak_bootstrap_service })
    "potj-db-admin"                   = jsonencode(local.db.potj_admin)
    "potj-db-app"                     = jsonencode(local.db.potj_app)
    "potj-db-mcp"                     = jsonencode(local.db.potj_mcp)
    "potj-keycloak-db"                = jsonencode(local.db.keycloak)
    "potj-db-ca"                      = module.postgres.ca_certificate
    "cockpit-push-token"              = scaleway_cockpit_token.push.secret_key
    "cockpit-logs-token"              = scaleway_cockpit_token.push_logs.secret_key
    "postgres-instance-admin"         = jsonencode(module.postgres.instance_admin)
  }
}

module "secrets" {
  source    = "../../modules/secrets"
  secrets   = local.secrets
  names     = toset(nonsensitive(keys(local.secrets)))
  protected = var.protect_secrets ? ["potj-os-secret-key"] : []
  # The municipalities' IdP client secrets, from the private list (see
  # stacks/apps): created empty, a person writes the value.
  empty = toset([
    for m in yamldecode(file("${path.module}/../../../municipalities/${var.env}/municipalities.yaml")).municipalities :
    m.idp.clientSecretRef.name if try(m.idp.clientSecretRef.name, null) != null
  ])
}

# Supplied: the LLM API key, write-only so it never enters the state.
resource "scaleway_secret" "llm" {
  name = "llm-api-key"
  path = "/potj"
}

resource "scaleway_secret_version" "llm" {
  secret_id       = scaleway_secret.llm.id
  data_wo         = var.llm_api_key
  data_wo_version = var.llm_api_key_version
}
