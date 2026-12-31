# Plan: Prompts on the Job on Scaleway (nl-ams), as code

**Status:** draft (2026-12-03)

This plan describes how [plan.md](plan.md)'s production target runs on
Scaleway in Amsterdam (region `nl-ams`, zones `nl-ams-1/2/3`), with every
cloud resource managed by OpenTofu. The charts in this repository stay the
unit of deployment for the application; OpenTofu builds what they run on.

Scaleway facts were checked against Scaleway's documentation and the
`scaleway/scaleway` provider (2.94.1) on 2026-12-03. Items marked
**verify** are not documented and must be proven in the spikes of §10
before production.

## 1. Target architecture

```mermaid
flowchart TB
  U[Browser / MCP client] --> LB[Scaleway Load Balancer<br/>reserved IPv4 + IPv6]
  subgraph VPC["VPC nl-ams · Private Network"]
    LB --> GW[Traefik Gateway]
    subgraph K["Kapsule (pools in nl-ams-1/2/3)"]
      GW --> WEB[web ×2] & AS[assets ×2] & MCP[gomcp ×1] & KC[Keycloak ×2]
      WEB --> V[Valkey]
      WEB --> FS[(File Storage<br/>sfs-standard, RWX)]
    end
    WEB --> PG[(Managed PostgreSQL 17, HA<br/>DBs potj + keycloak)]
    KC --> PG
    MCP --> RR[(Read replica)]
    PG -.-> RR
  end
  WEB -.-> TEM[Transactional Email<br/>fr-par]
  WEB -.-> LLM[LLM endpoint]
```

| Concern | plan.md (generic production) | On Scaleway |
| --- | --- | --- |
| Cluster | Managed Haven cluster | Kapsule, Cilium, one node pool per zone, dedicated control plane |
| PostgreSQL | Managed, `mode: external` | Managed Database for PostgreSQL 17, HA, private network, read replica for MCP |
| Valkey / Redis | Own StatefulSet | Own StatefulSet, unchanged (§6) |
| RWX for media | Provider class | File Storage, StorageClass `sfs-standard` |
| Gateway | Open question | Own Gateway per installation (`potj-gateway`) on Traefik, behind a Scaleway LB |
| TLS | ACME | cert-manager + Let's Encrypt (HTTP-01 through the Gateway) |
| Secrets | Open question | Scaleway Secret Manager → External Secrets Operator |
| DNS | — | Scaleway Domains & DNS, records in OpenTofu |
| Images | ghcr.io | ghcr.io, unchanged (public images) |
| Mail | SMTP relay | Transactional Email (TEM), fr-par only |
| Logs / metrics | Loki | Cockpit: Scaleway-side metrics, and Alloy pushes the metrics of gomcp and the web app and every pod's log (§4.4); Alloy is also the Haven log aggregation |

## 2. Everything from OpenTofu

Every layer, the application included, is applied by OpenTofu. The Helm
charts stay: OpenTofu installs them with the `hashicorp/helm` provider's
`helm_release` resource. They are not rewritten as OpenTofu modules.

| Stage (own state) | What | Providers |
| --- | --- | --- |
| `bootstrap` | Scaleway projects, IAM applications and policies for CI, state buckets | `scaleway` (applied by a human, rarely) |
| `platform` | VPC, Private Network, Kapsule, pools, PostgreSQL, File Storage, LB IPs, DNS, TEM domain, Secret Manager secrets, Cockpit data sources | `scaleway`, `random` |
| `addons` | cert-manager, Traefik + GatewayClass, External Secrets Operator + `ClusterSecretStore` + `ExternalSecret`s, Keycloak operator, Alloy, Grafana dashboards, ClusterIssuer, namespace `potj` with pod security `restricted` | `helm`, `kubernetes`, `grafana` |
| `apps` | The three releases from `charts/`: `potj-gateway`, then `potj-idm`, then `potj` (`depends_on` gives the order of `dev-up.sh`) | `helm` |

The stages are separate states. The `helm` and `kubernetes` providers can't
be configured from a cluster that is created in the same apply. `apps` is
split from `addons` because it changes on every release and every onboarded
municipality, while the add-ons change rarely.

The CloudNativePG operator is **not** installed on Scaleway: both releases
run with `mode: external`.

### 2.1 Why `helm_release`, not modules

Research (provider 3.3.0, December 2026):

- **Hooks run.** `helm_release` uses the Helm SDK, so the `db-init`,
  `setup` and keycloak-config-cli hook Jobs run exactly as with `helm
  upgrade`. `lookup` (generated secrets) works: at apply time against the
  cluster, and at plan time through a server-side dry run.
- **Rewriting the charts as modules** (`kubernetes_manifest` or the
  `kubectl` provider) loses hook ordering, `lookup` and `helm test`.
  `kubernetes_manifest` also needs every CRD (Gateway API, Keycloak,
  cert-manager) to exist at plan time. The local k3d setup and its CI would
  need a second copy of everything. That costs the most work for the least
  gain.
- **Flux bootstrapped by OpenTofu** (`fluxcd/flux` provider, a
  `HelmRelease` per chart) handles these charts best on paper: it has
  separate wait settings for install and upgrade, runs `helm test`,
  remediates failed upgrades, and detects drift. But changes then reach the
  cluster through a controller after `tofu apply` has finished, so the plan
  no longer shows what will change. Keep it as the fallback if the
  limitations below become a burden.

### 2.2 How the charts are driven

```hcl
resource "helm_release" "potj" {
  name            = "potj"
  namespace       = "potj"
  chart           = local.charts["prompts-on-the-job"]
  values          = [
    file("${local.env_dir}/app.yaml"),
    file(local.municipalities_file),    # from the private repository
    yamlencode(local.platform_values),   # endpoints from the platform outputs
  ]
  wait            = false   # see below
  timeout         = 1800    # slowest migration
  cleanup_on_fail = false   # keep failed hook Jobs for their logs
  set             = [{ name = "chartHash", value = local.chart_hash["prompts-on-the-job"] }]
  depends_on      = [helm_release.potj_idm]
}
```

Known limitations, and how they are handled:

| Limitation | Handling |
| --- | --- |
| `wait` can't be off for install and on for upgrade; `atomic` forces wait | `wait = false` always. Helm still blocks on hook Jobs, so a failed migration still fails the apply before new pods start. A post-apply check (below) confirms the rollouts. |
| Changes to a **local** chart's templates are not detected without a `Chart.yaml` version bump (provider issue #515) | Pass a hash of the chart directory as a dummy value (`sha1(join("", [for f in fileset(dir, "**") : filesha1("${dir}/${f}")]))`), so any template change is a diff. |
| `tofu plan` shows changed values, not the rendered manifests | Enable `experiments = { manifest = true }` in staging to see full diffs. It is still experimental (inconsistent-plan errors reported), so production stays without it until it has proven stable in staging. |
| No `helm test` in the provider | A `terraform_data` resource triggered by the release revision runs `kubectl rollout status` and `helm test` with `local-exec`, so the apply fails when the release is unhealthy. |
| Values in state are plain text | The charts take all secrets from `existingSecret`s that ESO creates, so the values hold no secrets. Where one is needed, `set_wo` (write-only, OpenTofu ≥ 1.11) keeps it out of state. State encryption is on anyway. |
| An interrupted apply leaves the release `pending-upgrade` | Runbook: `helm rollback` (or `helm history` + delete the pending release Secret), then re-apply. CI runs applies with a concurrency lock per environment. |

Onboarding a municipality becomes: a pull request edits
`production/municipalities.yaml` in the private repository
`prompts-on-the-job/municipalities`; the merge starts a deploy, which after
approval updates `potj` and `potj-idm`.

## 3. Repository layout

The infrastructure lives in this repository next to the charts, so a
change that needs both (for example a new Secret) is one pull request.

```text
infra/
├── bootstrap/                 # projects, IAM, state buckets (local state → migrated)
├── modules/
│   ├── network/               # VPC, Private Network
│   ├── kapsule/               # cluster, pools per zone, File Storage tag
│   ├── postgres/              # instance, read replica, databases, users, privileges
│   ├── edge/                  # reserved LB IPs, DNS records, TEM domain
│   └── secrets/               # Secret Manager secrets (generated + supplied)
├── stacks/
│   ├── platform/              # the Scaleway resources of one environment
│   ├── addons/                # helm/kubernetes: cert-manager, traefik, ESO, …
│   └── apps/                  # ExternalSecrets + helm_release of charts/
└── envs/
    ├── staging/
    │   ├── platform/          # backend.tf (+ encryption), main.tf, terraform.tfvars
    │   ├── addons/
    │   └── apps/
    └── production/
        ├── platform/
        ├── addons/
        └── apps/
```

- Two Scaleway **projects**, `potj-staging` and `potj-production`, one
  per environment; IAM policies are scoped to one project.
- Each stage has its own state (§2). `addons` and `apps` get the
  kubeconfig and the endpoints through `terraform_remote_state` on
  `platform`.
- Pins: OpenTofu ≥ 1.11 (write-only attributes), `scaleway/scaleway ~>
  2.94`, `hashicorp/helm ~> 3.3`, add-on chart versions pinned in the
  `addons` module, like `platform/` pins operators today.

### State

- Backend: S3 on Scaleway Object Storage, a bucket per project in
  `nl-ams`, versioning on. Object Storage supports conditional writes since
  2026-05, so OpenTofu's native lock file works (`use_lockfile = true`);
  no DynamoDB-style lock table is needed.
- **State encryption on** (OpenTofu `encryption` block, PBKDF2 key from a
  CI secret): the state holds generated passwords, the PostgreSQL CA and
  the kubeconfig.

```hcl
terraform {
  backend "s3" {
    bucket                      = "potj-production-tfstate"
    key                         = "platform.tfstate"
    region                      = "nl-ams"
    endpoints                   = { s3 = "https://s3.nl-ams.scw.cloud" }
    use_path_style              = true
    use_lockfile                = true
    skip_credentials_validation = true
    skip_region_validation      = true
    skip_requesting_account_id  = true
  }
}
```

## 4. Network and cluster

### 4.1 Network

- One VPC in `nl-ams`, one Private Network (e.g. `172.16.0.0/22`) shared
  by the cluster, PostgreSQL and the read replica. None of the data
  services gets a public endpoint.
- A Public Gateway is not needed for egress if nodes keep public IPs (the
  Kapsule default); decide in §12. With private-only nodes, add a Public
  Gateway with NAT per zone.

### 4.2 Kapsule

```hcl
resource "scaleway_k8s_cluster" "potj" {
  name                        = "potj-${var.env}"
  version                     = "1.37"            # see below
  cni                         = "cilium"
  type                        = var.env == "production" ? "kapsule-dedicated-4" : "kapsule"
  private_network_id          = module.network.private_network_id
  delete_additional_resources = false
  tags                        = ["scw-filestorage-csi"]   # enables the File Storage CSI driver
  auto_upgrade { enable = true; maintenance_window_day = "tuesday"; maintenance_window_start_hour = 3 }
}

resource "scaleway_k8s_pool" "zone" {
  for_each    = toset(["nl-ams-1", "nl-ams-2", "nl-ams-3"])
  cluster_id  = scaleway_k8s_cluster.potj.id
  name        = "pool-${each.key}"
  zone        = each.key
  node_type   = "POP2-2C-8G"    # POP2: qualified for File Storage
  size        = 1
  min_size    = 1
  max_size    = 3
  autoscaling = true
  autohealing = true
  labels      = { "potj/zone" = each.key }   # native labels, not tags (tags stop labelling 2027-02-28)
}
```

- **Multi-AZ**: one pool per zone on one Private Network, which is how
  Scaleway documents multi-AZ Kapsule. Workloads get
  `topologySpreadConstraints` on `topology.kubernetes.io/zone` (chart
  values; check the charts render them).
- **Control plane**: `kapsule-dedicated-4` in production (two API replicas,
  SLA, audit logs); mutualized in staging. Known limit: the API endpoint
  sits behind a load balancer in the region's first zone, so losing that
  zone makes the API unreachable even though workloads keep running.
- **Version**: 1.37, the newest minor version Kapsule offers (December
  2026), checked on staging with all add-ons. Minor upgrades by changing
  `version` in a pull request, patch upgrades via `auto_upgrade`.
- **Node type**: File Storage's CSI driver is qualified on POP2 and needs at
  least one POP2 pool, so all pools are POP2. The chart requests add up to
  roughly 2.5 vCPU and 6 GB (web ×2, assets ×2, gomcp, Keycloak ×2,
  Traefik ×2, add-ons). Three `POP2-2C-8G` nodes (6 vCPU, 24 GB) hold
  that with room to lose a node; the autoscaler adds nodes for peaks. Move
  to `POP2-4C-16G` if load tests show it is needed (§13).
- `metrics-server` ships with Kapsule (Haven check).

### 4.3 Ingress path

- A `scaleway_lb_ip` (IPv4 and IPv6 flexible IPs) is reserved in OpenTofu,
  so DNS never changes when the Service is recreated.
- Traefik is installed by the `addons` stage with its Kubernetes Gateway
  provider and GatewayClass `traefik`, and its Service annotated with
  `service.beta.kubernetes.io/scw-loadbalancer-ip-ids` (the reserved IPs),
  `…-flexible-ip-types: ipv4,ipv6` and `…-zone`. Traefik is chosen over
  Envoy Gateway because it is what local and CI already run, so the
  Gateway's behaviour (timeouts on MCP streams, WebSockets, forwarded
  headers) is tested before production.
- The LB passes the client IP to Traefik with PROXY protocol v2, and Traefik
  puts it in `X-Forwarded-For` for daphne, Keycloak and gomcp: see
  [Client IP](#client-ip). Checked on staging on 2026-12-10.
- `potj-gateway` is installed per installation with
  `gatewayClassName: traefik`, `listeners.httpsPort: 443` — this closes
  plan.md open question 1.
- Haven needs **multi-AZ** LB; the Scaleway LB is zonal. A failure of its
  zone takes the entry point down until the LB is recreated in another zone
  (documented in the runbook, tested once in staging).

#### Client IP

| Side | Setting (`infra/stacks/addons/main.tf`) |
| --- | --- |
| Load balancer | Annotation `…/scw-loadbalancer-proxy-protocol-v2: "true"` on the Service: sends the PROXY header, for all ports |
| Service | `externalTrafficPolicy: Local`: Traefik sees the address the LB connects from. With `Cluster` it can be replaced by a node's or an internal address |
| Traefik | `proxyProtocol.trustedIPs` on `web` and `websecure`: the Private Network's subnet |

- **Who is trusted:** the LB gets its private address from the subnet when
  it is attached, and another one when it is recreated, so Traefik trusts
  the whole subnet. The nodes are in it too; pods are not.
  `forwardedHeaders.trustedIPs` stays empty, so a client cannot supply its
  own `X-Forwarded-For`.
- **Callers inside the cluster:** the web and gomcp pods call
  `auth.<domain>`, and cert-manager checks an HTTP-01 challenge before Let's
  Encrypt does. With PROXY protocol on, Scaleway sets the Service's `ipMode`
  to `Proxy`, so these go through the LB and the applications see the node's
  public address. A caller that skips the LB has no PROXY header; Traefik
  accepts that. So Scaleway's `…-use-hostname` annotation, for ingress
  controllers that insist on the header, is not needed.
- **`Local` needs a health check:** only nodes running Traefik accept
  traffic. The LB asks each node every 2 seconds and stops using it after 2
  failures (`…-health-check-*`). Traefik accepts connections for 15 seconds
  after it is told to stop, so the LB notices in time.

Only one combination breaks all traffic: the LB sends the header and
Traefik has no `proxyProtocol` setting. Every request is then a
`400 Bad Request` or a TLS error. The others only lose the client IP
(tested with Traefik 3.8.0):

| LB sends the header | Traefik | Result |
| --- | --- | --- |
| no | any | Works, `X-Forwarded-For` has the LB's address |
| yes | trusts the LB | Works, `X-Forwarded-For` has the client's address |
| yes | has `trustedIPs`, without the LB | Works, `X-Forwarded-For` has the LB's address |
| yes | no `proxyProtocol` setting | **All traffic fails** |

So on a running cluster, turn it on in Traefik before the load balancer.

**Check it** after the `addons` and `apps` stages:

1. Check that both sides are set, and that the site works over IPv4 and
   IPv6:

   ```sh
   kubectl -n traefik rollout status deploy/traefik
   kubectl -n traefik get svc traefik -o yaml | grep -E 'proxy-protocol|externalTrafficPolicy'
   curl -4 -sSI https://www.<domain> | head -1
   curl -6 -sSI https://www.<domain> | head -1
   ```

   Then sign in, which makes the web pods call `auth.<domain>`.
2. Check the client IP. Keycloak logs it for a request with an unknown
   client, so this needs no account:

   ```sh
   curl -sS -o /dev/null 'https://auth.<domain>/realms/potj/protocol/openid-connect/auth?response_type=code&client_id=client-ip-test'
   kubectl -n potj logs -l app=keycloak --since=2m | grep client-ip-test
   ```

   For gomcp, call a tool of the MCP server and look at the `ip` field of
   its log, in a release that has it (after 1.5.0):

   ```sh
   kubectl -n potj logs deploy/potj-mcp --since=10m | grep '"ip"'
   ```

   Or in Cockpit: `{namespace="potj", container="mcp"} | json | ip != ""`.

   | `ipAddress` or `ip` | Meaning |
   | --- | --- |
   | Your own public address | It works |
   | In the Private Network (`172.16.0.0/22`) | The LB does not send the header: look for the annotation on the Service |
   | Another internal address | Traefik does not trust the address the LB connects from |

3. Check an HTTP-01 challenge from inside the cluster. This follows the
   route of cert-manager's own check and must give a `301`:

   ```sh
   kubectl run curl -n default --rm -it --restart=Never --image=curlimages/curl -- \
     -sSI http://www.<domain>/.well-known/acme-challenge/test
   ```

   The next renewal is the full check: `kubectl -n potj get certificate`.

**Turn it off** by having the LB stop sending the header. This is safe at any
time, and takes effect as soon as the LB is updated. Not tried yet on a
cluster:

```sh
kubectl -n traefik annotate svc traefik service.beta.kubernetes.io/scw-loadbalancer-proxy-protocol-v2-
```

A later upgrade of the Traefik release can turn it on again. To keep it
off, also remove the annotation from `infra/stacks/addons/main.tf`, and
leave the Traefik settings in place.

### 4.4 Metrics and logs

Cockpit does not scrape; custom metrics have to be pushed to it. One
Grafana Alloy pod (namespace `monitoring`, `addons` stage) scrapes port 9464
of the gomcp pods every minute and pushes the result to the Cockpit data
source `potj-<env>-metrics`, which keeps it for 31 days. View it in the
project's Cockpit: Grafana → Explore, for example
`sum by (potj_organization) (increase(potj_mcp_requests_total[1d]))`. So
Cockpit also holds the organizations' slugs.

The web pods are not scraped: they push their metrics to the same Alloy
every minute, with OTLP over HTTP on port 4318, and Alloy pushes them on to
the same data source, with `job="potj-web"` and the pod's name as
`instance`. The metrics are in
[interfaces.md](interfaces.md#metrics). Only the usage counters
(`kik_os_*_total`) have the hub; latency and errors are for all hubs
together, because a histogram per hub would cost a dozen series each.

- The `apps` stage turns this on with `web.otlp.endpoint`
  (`http://alloy.monitoring.svc.cluster.local:4318`) and
  `networkPolicy.egress.otlp`. The network policy of Alloy only lets the web
  pods in, and only on that port.
- A push has no `up`. `count(target_info{job="potj-web"})` is the number of
  pods that sent something in the last 5 minutes.
- While Alloy is away nothing is lost but detail: the counters are
  cumulative, so the next push has the total. What a pod counted since its
  last push is lost when it is killed.
- `increase()` misses the first value of a new series, so one single error
  after a pod started can be missing from a dashboard.
- The dashboards "MCP server" and "Web app" are in the folder "Prompts on the
  Job" of that Grafana. The `addons` stage installs every
  `infra/stacks/addons/dashboards/*.json`. To change one: edit it in Grafana,
  export the JSON (without "Export for sharing externally") and commit it.
  The next apply replaces what was only changed in Grafana.
- The configuration of Alloy is `infra/stacks/addons/metrics.alloy`.
- Port 9464 is not in the Service or the HTTPRoute, and the network policy
  only lets Alloy reach it (`networkPolicy.metricsPeers`).
- Alloy has a Cockpit token that can only push metrics. The provider calls
  `scaleway_cockpit_token` deprecated and prefers IAM keys, but IAM has no
  permission set that only allows pushing (December 2026).

The same Alloy pod reads every pod's log through the Kubernetes API and
sends it to the Cockpit data source `potj-<env>-logs`, which keeps them for
7 days. There is no log store in the cluster. View them in the same
Grafana: Explore, data source `potj-<env>-logs`, for example
`{namespace="potj", container="mcp"} |= "ERROR"`. The labels are
`namespace`, `pod` and `container`; Loki names the service after the
container.

- The configuration is `infra/stacks/addons/logs.alloy`. Alloy has a
  second token, which can only push logs.
- One Alloy pod reads all logs, so nothing runs on every node and namespace
  `monitoring` keeps pod security `restricted`. The price is load on the
  Kubernetes API, which streams the logs; with this cluster's few pods that
  is small. While Alloy restarts, a few seconds of logs can be missed.
- Cockpit holds what the logs contain, personal data included, for 7 days.
- Every namespace is sent, the platform's (Traefik, cert-manager, External
  Secrets, the operators) included: their logs are what explains a failing
  certificate, secret or route. Cockpit's usage page shows the volume. If
  one container turns out too chatty, drop it or its noisy lines in
  `logs.alloy` before they are sent.
- Haven's log aggregation check looks for a pod whose name contains a known
  agent; `alloy` is one of them.

## 5. Managed PostgreSQL

### 5.1 Instance

```hcl
resource "scaleway_rdb_instance" "potj" {
  name           = "potj-${var.env}"
  engine         = "PostgreSQL-17"
  node_type      = "DB-PRO2-XXS"                  # sized after load tests
  is_ha_cluster  = var.env == "production"
  disable_backup = false
  backup_schedule_frequency = 24
  backup_schedule_retention = 14
  volume_type    = "sbs_5k"
  volume_size_in_gb = 50
  private_network { pn_id = module.network.private_network_id; enable_ipam = true }
  # no load_balancer block: no public endpoint
  settings = { max_connections = "200" }
}

resource "scaleway_rdb_read_replica" "mcp" {
  instance_id = scaleway_rdb_instance.potj.id
  same_zone   = false
  private_network { private_network_id = module.network.private_network_id; enable_ipam = true }
}
```

- **PostgreSQL 17**: Managed Databases offer 16 and 17, not 18. The local
  CNPG images (`18.7`) are changed to a 17 image so CI tests the major
  version production runs (§6).
- One instance with two logical databases, `potj` and `keycloak` (plan
  §5.3). Keycloak's load is small; a separate instance can follow if
  isolation is wanted.
- The read replica backs `postgresql.external.replicaHost` for MCP. In
  staging the replica may be skipped (`mcp.database.target: primary`).
- `instance.certificate` → Secret Manager → Secret `potj-db-ca` (key
  `ca.crt`) for `sslmode=verify-full`.

### 5.2 Users and rights

| Role | OpenTofu | Rights set by |
| --- | --- | --- |
| `potj_admin` | `scaleway_rdb_user`, `scaleway_rdb_privilege` `all` on `potj` | Owns everything it creates (migrations, hub schemas) |
| `potj_app` | user, privilege `none` | `db-init` (default privileges, grants) |
| `potj_mcp` | user, privilege `none`; password URL-safe (gomcp DSN) | `db-init` |
| `keycloak` | user, privilege `all` on `keycloak` | Owns its database |

Scaleway's privilege levels apply only to objects that exist when they are
set; the chart's `db-init` Job already manages the real grants and default
privileges, so OpenTofu sets only what is needed to connect and owns no
grants. `lifecycle { ignore_changes = [permission] }` on the app and MCP
privileges stops drift when Scaleway reports them as `custom`.

Passwords come from `random_password` (length 32, URL-safe for
`potj_mcp`) and are written to Secret Manager only.

### 5.3 What must be proven (spike, §10)

The managed service has no superuser. The design depends on:

1. pgvector is a supported extension
   ([Scaleway: PostgreSQL extensions](https://www.scaleway.com/en/docs/managed-databases-for-postgresql-and-mysql/reference-content/postgresql-extensions/)).
   What remains to check is that `db-init` can create it as `potj_admin`
   rather than the instance's default admin user. Fallback: create it once
   as the default admin user from a one-off CI step.
2. `potj_admin` can `CREATE SCHEMA` in `potj` (hub schemas) with the
   `all` privilege (**verify**).
3. `ALTER DEFAULT PRIVILEGES FOR ROLE potj_admin … TO potj_app/potj_mcp`
   and `GRANT USAGE ON SCHEMA` run as `potj_admin` (allowed for objects it
   owns; **verify**). `db-init` in external mode already uses the admin
   role.

### 5.4 Backups

- Daily logical backups kept 14 days, and snapshots before every major
  change. Scaleway documents **no point-in-time recovery**, so the RPO is
  up to 24 hours; this is accepted (decided 2026-12-03). No extra dump or
  WAL archiving.
- Restore drill in staging: restore a backup to a new instance, point the
  release at it, run `helm test` and `e2e.sh`.

## 6. Valkey in the cluster

Decided 2026-12-03: no managed Redis. The chart's own Valkey StatefulSet
(plan §4.5) runs in the cluster, as locally: single replica, no
persistence, password from a Secret, NetworkPolicy so only web pods
connect. It holds cache and the Channels layer only; losing it drops cache
and in-flight socket messages, nothing durable. No chart change is needed.

- The password Secret (`potj-valkey`, key `password`) comes from Secret
  Manager like the other secrets (§9), so it is stable across reinstalls.
- Valkey's pod runs on one node; when that node or zone fails, Kubernetes
  reschedules it elsewhere within a minute.
- Moving to Scaleway Managed Redis later (`cluster_size = 2`, the HA mode
  with one primary that `channels_redis` needs) would need an external mode
  in the chart with `rediss://` and the provider CA; it is not planned.

## 7. Storage for media

- The `scw-filestorage-csi` cluster tag enables the preinstalled driver;
  the chart sets `persistence.storageClass: sfs-standard`, `size: 25Gi`
  (the minimum).
- File Storage replicates data three times **within one zone**. Web pods in
  other zones mount it over the network. Losing that zone makes uploads
  unavailable; backups of the file system go to Object Storage with a
  nightly CronJob (restic or rclone).
- Later option that removes the RWX volume and its zone dependency: media on
  Object Storage through `django-storages` (a Kik-OS change; not in this
  plan).

## 8. Edge: DNS, TLS, mail

- **DNS**: zones in Scaleway Domains & DNS. Production uses `www.`,
  `mcp.` and `auth.promptsonthejob.nl`. Staging uses its own domain,
  `promptsonthejob.dev` (`www.`, `mcp.`, `auth.`), as a zone in the staging
  project, so the two projects share no DNS zone and staging can be
  created and destroyed without touching production's records. OpenTofu
  creates the A/AAAA records pointing at the reserved LB IPs, an apex
  redirect to `www.`, and the TEM records. `.dev` is on the HSTS preload
  list (HTTPS only), which staging needs anyway.
- **TLS**: cert-manager (installed by `addons`) with a Let's Encrypt
  ClusterIssuer using HTTP-01 through the Gateway (cert-manager's
  `enableGatewayAPI`). DNS-01 via `cert-manager-webhook-scaleway` stays an
  option if HTTP-01 is blocked; it adds a webhook and an API key, so it is
  not the default.
- **Mail**: Transactional Email, `scaleway_tem_domain` plus SPF, DKIM, MX
  and DMARC records in OpenTofu, SMTP at `smtp.tem.scaleway.com:587`. TEM is
  hosted in **fr-par**, so mail content leaves the Amsterdam region (it
  stays in the EU); accepted (decided 2026-12-03).

## 9. Secrets

- Source of truth: **Scaleway Secret Manager** in the environment's project.
  OpenTofu creates every secret: generated ones (`random_password`:
  `KIK_SECRET_KEY`, `KIK_OS_SECRET_KEY`, database and Valkey passwords,
  Keycloak bootstrap admin and service account) and supplied ones
  (`KIK_LLM_API_KEY`, TEM SMTP credentials, municipality IdP client secrets),
  where OpenTofu creates the secret and a human writes the version.
- `KIK_OS_SECRET_KEY` gets `lifecycle { prevent_destroy = true }`: losing
  it makes stored OIDC credentials unreadable.
- **External Secrets Operator** with the Scaleway provider syncs them into
  the `potj` namespace as the Secrets the charts expect (`potj-web-secrets`,
  `potj-db-admin`, `potj-db-app`, `potj-db-mcp`, `potj-db-ca`, `potj-valkey`,
  `potj-keycloak-*`, `potj-web-oidc`, `idp-<slug>`). The
  `ExternalSecret` manifests live in `infra/stacks/apps`. This closes
  plan.md open question 2.
- Risk: ESO's Scaleway provider is rated **alpha**. Pin ESO, test upgrades
  in staging. Fallback without changing the charts: OpenTofu writes the
  `kubernetes_secret`s itself in the `addons` stage.
- CI authenticates with a per-project IAM application API key
  (`SCW_ACCESS_KEY`/`SCW_SECRET_KEY` in the GitHub environment), with a
  policy limited to that project.

## 10. Phases

0. **Bootstrap** — create both projects, IAM applications, state
   buckets; move the DNS of `promptsonthejob.nl` (production project) and
   `promptsonthejob.dev` (staging project) to Scaleway. Step by step in
   [the setup runbook](runbooks/setup.md).
1. **Spikes** (one day, in staging, by hand or a throw-away OpenTofu
   config): PostgreSQL rights of §5.3, File Storage mounted on
   `BASIC3-X` nodes across zones (no POP2 pool),
   Traefik Gateway behind a Scaleway LB with a reserved IPv4/IPv6.
   The outcome may change §5–§7.
2. **Platform** — `network`, `kapsule`, `postgres`, `edge`,
   `secrets` modules; `envs/staging/platform`. CI: `tofu fmt`, `validate`,
   `tflint`, `trivy config`/`checkov`, and `tofu plan` posted on the pull
   request.
3. **Add-ons** — cert-manager, Traefik + GatewayClass, ESO +
   `ClusterSecretStore` + `ExternalSecret`s, Keycloak operator (from
   `platform/keycloak-operator`), Alloy, namespace `potj` with
   pod security `restricted`. Run the Haven Compliancy Checker against
   staging and record which checks fail and why.
4. **Chart changes** — PostgreSQL 17 locally,
   topology spread on zones, `environments/staging/*.yaml` with Scaleway
   values (`sfs-standard`, external hosts from OpenTofu outputs, the Private
   Network CIDR in `networkPolicy.egress.database`, Traefik namespace in
   `gatewayPeers`). Verify Keycloak's JDBC `urlProperties` with
   `sslmode=verify-full` and the CA.
5. **Images** — CI in prompts-on-the-job and gomcp pushes to ghcr.io;
   the cluster pulls the public images from there.
6. **Staging deployment** — the `apps` stage (§2.2): the three releases
   by `helm_release`, rollout check and `helm test` after apply, then
   `e2e.sh` against the staging domain with a test municipality.
7. **Operations** — backup restore drill (PostgreSQL, File Storage), zone
   failure exercise (drain one pool), alerting via Cockpit (node, LB,
   database metrics) and logs, runbook updates in the README.
8. **Production** — `envs/production` from the same modules, HA
   PostgreSQL + replica, dedicated control plane; apply through a GitHub
   environment with required reviewers; first municipality onboarded with
   the existing flow.

### CI flow

| Trigger | Job |
| --- | --- |
| Pull request | Lint: charts, scripts, `tofu fmt` and `validate` |
| Pull request with the label `deploy-staging` | Deploy to staging |
| Merge to `main`, here or in `municipalities` | Deploy to staging, then offer the same commit for production |
| Approval by a reviewer of the GitHub environment `production` | Deploy to production |

Decided 2026-12-31: the reviewer approves before the production plan is
made, not after. Making the plan needs the state passphrase, and the state
holds the cluster's admin credentials, so a plan job without approval would
give them to everyone who can merge. Instead the deploy stops by itself when
a plan deletes or replaces protected resources, and every applied plan is
stored ([infra/README.md](../infra/README.md#deploying-an-environment)).

## 11. Haven compliance on this setup

| Check | Status |
| --- | --- |
| Multiple availability zones | Nodes in three zones — passes; LB, File Storage and the API endpoint are zonal (documented risk) |
| ≥ 3 masters / ≥ 3 workers | Managed control plane (etcd ×3 multi-AZ); 3 worker nodes minimum — checker outcome to **verify** |
| CNCF conformance | Kapsule — **verify** with the checker |
| Node security (AppArmor/SELinux) | Node image — **verify** |
| metrics-server | Preinstalled |
| Log aggregation | Alloy (addons), logs in Cockpit |
| Automated HTTPS | cert-manager + Let's Encrypt |
| RWX volumes | File Storage `sfs-standard` |

Scaleway publishes no Haven statement for Kapsule; the checker run in phase
3 is the acceptance test.

## 12. Open questions

Decided 2026-12-03:

| # | Topic | Decision |
| --- | --- | --- |
| 1 | Domain | `promptsonthejob.nl` for production; `promptsonthejob.dev` for staging |
| 2 | RPO | 24 hours (Scaleway's daily backups) is acceptable |
| 3 | Data location | TEM (fr-par) for mail and Generative APIs (Paris) for the LLM are acceptable |
| 4 | Valkey | In the cluster, not Scaleway Managed Redis (§6) |
| 5 | Profile | MVP profile for the next seven months; staging kept running on one node (§13.2) |
| 6 | Registrar | Both domains stay at their registrar; their DNS moves to Scaleway as external zones ([the setup runbook](runbooks/setup.md) step 6) |
| 7 | Registry | The images stay on ghcr.io: they are public, so the cluster needs no copy and no pull secret |

Still open:

1. **Nodes**: public IPs on nodes (simpler) or private-only nodes with a
   Public Gateway for egress (smaller attack surface)?

## 13. Expected monthly costs

List prices from Scaleway's public product catalog API
(`api.scaleway.com/product-catalog/v2alpha1/public-catalog/products`),
`nl-ams`, EUR excluding VAT, 730 hours a month, read on 2026-12-03. Not
included: the LLM (usage-based), and traffic beyond the free allowances.

The budget is about €400 a month. The full configuration of §4–§6 costs
about €805–845 with staging, so the MVP phase (the next seven months) uses
a reduced profile. Every reduction is a variable in the same OpenTofu
modules, so moving to the full profile later is a `tfvars` change, not a
redesign.

### 13.1 MVP profile (production only)

| Item | Configuration | €/month |
| --- | --- | ---: |
| Kapsule control plane | Mutualized (one API replica, no SLA) | 0 |
| Nodes | 2 × `BASIC3-X2C-8G` (`nl-ams-1`, `nl-ams-2`) + 1 × `POP2-2C-8G` (`nl-ams-3`) ¹ | 140.12 |
| Node root volumes | 3 × 20 GB SBS 5K ² | 5.69 |
| Load balancer | LB-S + flexible IPv4 (IPv6 free) | 20.44 |
| PostgreSQL | `DB-PLAY2-NANO`, standalone, no read replica (`mcp.database.target: primary`) ³ | 31.54 |
| PostgreSQL storage + backups | 20 GB SBS 5K, 14 daily backups | ~3 |
| Valkey | In the cluster (§6) | 0 |
| File Storage | 25 GB (minimum) | 4.03 |
| Object Storage, Secret Manager | state, file backups, ~25 secrets | ~2 |
| DNS | External zone for `promptsonthejob.nl` ⁴ | 5.11 |
| Transactional Email | Free tier | ~0 |
| Cockpit | Scaleway-side metrics are free; those of gomcp (~1–5) and of two web pods (~13–20) cost €0.15 per million samples ⁶, the logs of `potj` €0.35 per GB | ~14–25 + logs |
| **Total** | | **≈ €230** (+ €5 for the staging zone) |

What the MVP profile gives up, compared with §4–§6:

| Reduction | Saves | Consequence |
| --- | ---: | --- |
| Staging on one node, not a copy of production | ~100 | Staging has one zone; releases are tested locally (k3d, CI) and on staging (§13.2) |
| Mutualized control plane | 80 | No SLA, no audit logs; the Kubernetes API can be briefly unavailable (running workloads are not affected) |
| PostgreSQL standalone `DB-PLAY2-NANO` instead of HA `DB-PRO2-XXS` | 90–125 | A node failure or maintenance means downtime until Scaleway restores the instance; the 24-hour RPO stays as decided |
| No read replica | 77 | MCP reads from the primary; fine at MVP load |
| Valkey in the cluster instead of managed Redis HA | 55 | A Valkey restart drops cache and in-flight socket messages only (§6) |
| `BASIC3-X2C-8G` instead of `POP2-2C-8G` nodes, where offered | 21 | Shared-vCPU cost-optimised type; same 2 vCPU / 8 GB |

The Haven-relevant parts stay: three nodes in three zones, RWX storage,
log aggregation, cert-manager.

Further optional cuts if needed:

- **`DB-PLAY2-PICO`** (−14): 1 vCPU; only if load tests show NANO idles.

### 13.2 Staging on one node

Staging runs all the time, on a single `BASIC3-X2C-8G` node in `nl-ams-1`
(`zones = ["nl-ams-1"]`), so a test needs no create. All of staging
requests about 1 vCPU and 2.3 GiB, which one node (1.8 vCPU, 6.2 GiB
allocatable) carries. File Storage works on it without a POP2 pool.
`nl-ams-1` is also the zone of the load balancer (`lb_zone`) and of the
database (Scaleway places it; the provider has no zone setting), so all of
staging is in one zone. BASIC3 is in low stock there; if a node can't be
had, use a `POP2-2C-8G` (`node_type_overrides`, ≈ €10 a month more).

| Item | €/month |
| --- | ---: |
| 1 × `BASIC3-X2C-8G` + root volume | 45.1 |
| Load balancer LB-S + IPv4 | 20.4 |
| PostgreSQL `DB-PLAY2-NANO` + 20 GB | ≈ 34.5 |
| File Storage 25 GB | 4.0 |
| Secrets, state, DNS zone | ≈ 7 |
| Cockpit: metrics of one web pod (§13.1) | ≈ 7–10 |
| **Total** | **≈ 120** |

Considered (December 2026), with what staging costs while idle and how long
until it is ready for a test:

| Option | €/month idle | Ready in |
| --- | ---: | --- |
| Destroy everything, create for a test (until December 2026) | ≈ 6 | 30–45 min, more when a new cluster's API is slow |
| **One node, always on** (chosen) | ≈ 120 | 0 |
| One node, parked: apps scaled to 0, LB removed | ≈ 91–94 | ≈ 5 min |
| One node, deep park: also the database deleted | ≈ 57–60 | ≈ 15–20 min, fresh data |
| Database in the cluster (CloudNativePG) instead of managed | ≈ 78 running | 0 |

Managed PostgreSQL and the load balancer cannot be paused, and a Kapsule
cluster keeps at least one node, so parking saves little on top of one
node. An in-cluster database would stop staging testing what production
depends on (database rights, `verify-full`, the private network). Parking
can still be added later on top of the single node if the budget needs it.

A full rebuild (destroy and create) remains possible; see infra/README.md
"Staging".

#### arm64 nodes (tested December 2026: no saving)

The cheapest arm64 type, `BASIC2-A2C-8G` (€25.19 a month against €43.23
for `BASIC3-X2C-8G`), would save ≈ €18 a node. All of production could
use it only in a region with it in two or three zones: `fr-par` has it in
two zones, which would save ≈ €82 a month for production and staging
together. `nl-ams` offers it only in `nl-ams-1`.

A test pool on staging showed that Kapsule runs `BASIC2-A` nodes, but
**File Storage does not**: Scaleway's driver (`filestorage-csi-node`)
runs only on a fixed list of node types, which has `BASIC3-X`, `POP2` and
`STANDARD2-A` but no `BASIC2-A`. The uploads volume can't be mounted
there. The qualified arm64 type, `STANDARD2-A2C-8G`, costs €42.78, the
same as `BASIC3-X2C-8G`. A mixed cluster (uploads on qualified nodes, the
rest on `BASIC2-A`) would save one node at most (≈ €18) for multi-arch
images and two architectures in one cluster. So: amd64, in `nl-ams`.
Reconsider if `BASIC2-A` gets File Storage support (the driver's node
affinity in `kube-system`).

### 13.3 After the MVP (full profile)

| Step | €/month |
| --- | ---: |
| PostgreSQL HA `DB-PRO2-XXS` ⁵ | +90–125 |
| Read replica for MCP | +77 |
| Dedicated control plane `kapsule-dedicated-4` | +80 |
| `POP2-2C-8G` nodes | +31 |

Production on the full profile (with Valkey in the cluster) is
≈ €490–530; staging on one node adds ≈ €120 (§13.2).

Notes:

1. `BASIC3-X` is not offered in `nl-ams-3` (and was out of stock in
   `nl-ams-1` on 2026-12-04), so that zone's pool is `POP2-2C-8G`
   (`node_type_overrides`). That also gives File Storage the POP2 pool the
   Kapsule how-to asks for.
2. The default root volume of a Kapsule node is not documented; 20 GB is
   Scaleway's recommended minimum.
3. The catalog splits a managed database into a "database node" price
   (zonal) and a "database management" price (regional); the sum is one
   standalone instance (`DB-PLAY2-NANO`: €0.0376 + €0.0056 an hour).
   Check against the console's estimate when creating it.
4. The domains stay at their registrar (registration not included). An
   external zone costs €5.11/month; staging's `promptsonthejob.dev` zone
   adds the same, permanently, because the zone outlives staging.
5. For HA the catalog has a "management multi-AZ" line whose use (HA
   standby, read replica, or both) is not documented; hence the range.
6. One series scraped every minute is about 44,000 samples a month. An idle
   gomcp has about 180 series (€1.20); every tool in use, and every
   organization, adds more. 1,000 series cost about €6.50. A web pod is
   estimated at 1,000–1,500 series (€6.50–10), not measured yet: most are
   the histogram of the pages, with a dozen series for every route, method
   and status in use. `count({job="potj-web"})` gives the real number.
