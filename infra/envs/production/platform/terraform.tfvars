# Production, MVP profile (docs/scaleway.md §13.1). project_id comes from
# `tofu output project_ids` in infra/bootstrap.
project_id = "5a6d1245-2768-45fd-9b4f-28864a84f3b4"

settings = {
  dns_zone              = "promptsonthejob.nl"
  kubernetes_version    = "1.37"
  control_plane_type    = "kapsule"       # full profile: kapsule-dedicated-4
  node_type             = "BASIC3-X2C-8G" # full profile: POP2-2C-8G
  pool_min_size         = 1
  pool_max_size         = 2
  postgres_node_type    = "DB-PLAY2-NANO" # full profile: DB-PRO2-XXS
  postgres_ha           = false           # full profile: true
  postgres_read_replica = false           # full profile: true
  tem_domain            = true
  protect_secrets       = true
}
