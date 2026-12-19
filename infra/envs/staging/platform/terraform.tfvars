# Staging (docs/scaleway.md §13.2): kept running on a single node, so a test
# needs no create. Production keeps one pool per zone.
project_id = "7bb6ac8e-dbd2-400e-8ba9-de1210ca9ad8"

settings = {
  kubernetes_version = "1.37"
  dns_zone           = "promptsonthejob.dev"
  tem_domain         = true
  # One node carries all of staging (about 1 vCPU and 2.3 GiB requested).
  # nl-ams-1, the zone of the load balancer (lb_zone default) and of the
  # database, so all of staging is in one zone. BASIC3 is in low stock
  # there; if a node can't be had, use node_type_overrides with POP2-2C-8G.
  zones         = ["nl-ams-1"]
  pool_min_size = 1
  pool_max_size = 2
  # Test data only: nothing to protect.
  protect_secrets = false
}
