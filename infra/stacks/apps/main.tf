# The apps stage (docs/scaleway.md §2.2): the Secrets the charts expect,
# synced from Secret Manager by External Secrets Operator, and the three
# releases from charts/, in the order of scripts/dev-up.sh. Providers are
# configured by the caller.

terraform {
  required_providers {
    helm    = { source = "hashicorp/helm" }
    kubectl = { source = "alekc/kubectl" }
    local   = { source = "hashicorp/local" }
  }
}

locals {
  repo_root = abspath("${path.module}/../../..")
  env_dir   = "${local.repo_root}/environments/${var.env}"
  namespace = var.namespace

  # Relative to the stage directory (path.module is relative too), so the
  # path in the state is the same on every machine: an absolute path made
  # each workstation and the CI runner see changed charts.
  charts = {
    for c in ["potj-gateway", "potj-idm", "prompts-on-the-job"] :
    c => "${path.module}/../../../charts/${c}"
  }
  # helm_release does not see template changes in a local chart unless its
  # version changes (provider issue #515): pass a hash of the chart files.
  chart_hash = {
    for c, dir in local.charts :
    c => sha1(join("", [for f in sort(fileset(dir, "**")) : filesha1("${dir}/${f}")]))
  }

  media_claim = "potj-media"
  # Alloy scrapes gomcp, and the web pods send it their metrics.
  alloy_peers = [{
    namespaceSelector = { matchLabels = { "kubernetes.io/metadata.name" = "monitoring" } }
    podSelector       = { matchLabels = { "app.kubernetes.io/name" = "alloy" } }
  }]
  # From the private repository, checked out in municipalities/ (infra/README.md).
  # A missing or unreadable list must fail: an empty one deactivates every hub.
  municipalities_file = "${local.repo_root}/municipalities/${var.env}/municipalities.yaml"
  municipalities      = yamldecode(file(local.municipalities_file)).municipalities
  idp_secrets = {
    for m in local.municipalities : m.idp.clientSecretRef.name => m.idp.clientSecretRef.key
    if try(m.idp.clientSecretRef.name, null) != null
  }
}

# --- Secrets (ExternalSecret per Kubernetes Secret) ---------------------------------

locals {
  # Secrets whose Secret Manager JSON maps 1:1 onto the Kubernetes Secret.
  extracted = toset([
    "potj-valkey", "potj-web-oidc",
    "potj-keycloak-bootstrap-admin", "potj-keycloak-bootstrap-service",
    "potj-db-admin", "potj-db-app", "potj-db-mcp", "potj-keycloak-db",
  ])

  external_secrets = merge(
    { for name in local.extracted : name => {
      dataFrom = [{ extract = { key = "name:${name}" } }]
    } },
    {
      "potj-web-secrets" = {
        data = [
          { secretKey = "KIK_SECRET_KEY", remoteRef = { key = "name:potj-web", property = "KIK_SECRET_KEY" } },
          { secretKey = "KIK_ADMIN_PASSWORD", remoteRef = { key = "name:potj-web", property = "KIK_ADMIN_PASSWORD" } },
          { secretKey = "KIK_OS_SECRET_KEY", remoteRef = { key = "name:potj-os-secret-key" } },
          { secretKey = "KIK_LLM_API_KEY", remoteRef = { key = "name:llm-api-key" } },
          { secretKey = "KIK_EMAIL_PASSWORD", remoteRef = { key = "name:smtp-credentials", property = "password" } },
        ]
      }
      "potj-db-ca" = {
        data = [{ secretKey = "ca.crt", remoteRef = { key = "name:potj-db-ca" } }]
      }
      "registry-pull" = {
        data = [{ secretKey = "password", remoteRef = { key = "name:registry-pull", property = "secret_key" } }]
        template = {
          type = "kubernetes.io/dockerconfigjson"
          data = {
            ".dockerconfigjson" = jsonencode({
              auths = {
                (var.registry_host) = {
                  username = "nologin"
                  password = "{{ .password }}"
                  auth     = "{{ printf `nologin:%s` .password | b64enc }}"
                }
              }
            })
          }
        }
      }
    },
    { for name, key in local.idp_secrets : name => {
      data = [{ secretKey = key, remoteRef = { key = "name:${name}" } }]
    } },
  )
}

resource "kubectl_manifest" "external_secret" {
  for_each = local.external_secrets
  yaml_body = yamlencode({
    apiVersion = "external-secrets.io/v1"
    kind       = "ExternalSecret"
    metadata   = { name = each.key, namespace = local.namespace }
    spec = merge(
      {
        refreshInterval = "1h"
        secretStoreRef  = { kind = "ClusterSecretStore", name = "scaleway" }
        target = merge(
          { name = each.key, creationPolicy = "Owner" },
          try({ template = each.value.template }, {}),
        )
      },
      try({ data = each.value.data }, {}),
      try({ dataFrom = each.value.dataFrom }, {}),
    )
  })
  wait_for_rollout = false
}

# --- Releases ----------------------------------------------------------------------

resource "helm_release" "gateway" {
  name      = "potj-gateway"
  namespace = local.namespace
  chart     = local.charts["potj-gateway"]
  values = [
    file("${local.env_dir}/gateway.yaml"),
    yamlencode({
      domain           = var.domain
      gatewayClassName = "traefik"
      # Traefik's entrypoint ports; its Service exposes them on 80/443.
      listeners = { httpsPort = 8443, http = { enabled = true, port = 8000 } }
      tls       = { clusterIssuer = "letsencrypt" }
      apex      = { enabled = true }
      chartHash = local.chart_hash["potj-gateway"]
    }),
  ]
  wait    = true
  timeout = 600
}

resource "helm_release" "idm" {
  name      = "potj-idm"
  namespace = local.namespace
  chart     = local.charts["potj-idm"]
  values = [
    file("${local.env_dir}/idm.yaml"),
    file(local.municipalities_file),
    yamlencode({
      domain = var.domain
      keycloak = {
        bootstrapAdmin = {
          existingSecret        = "potj-keycloak-bootstrap-admin"
          serviceExistingSecret = "potj-keycloak-bootstrap-service"
        }
      }
      database = {
        mode = "external"
        external = {
          host           = var.postgres.host
          port           = var.postgres.port
          database       = "keycloak"
          existingSecret = "potj-keycloak-db"
          # TODO(phase 4): verify-full needs the CA inside the Keycloak pod.
          urlProperties = "sslmode=require"
        }
      }
      realm     = { webClient = { existingSecret = true } }
      local     = { enabled = false }
      chartHash = local.chart_hash["potj-idm"]
    }),
  ]
  # The keycloak-config-cli hook Job waits for Keycloak and applies the realm.
  wait       = true
  timeout    = 1800
  depends_on = [helm_release.gateway, kubectl_manifest.external_secret]
}

# --- Uploads volume -------------------------------------------------------------
# Created here, not by the chart (persistence.existingClaim), so it can be
# bound and given to the web pods' UID before the release starts any pod:
# File Storage ignores fsGroup on ReadWriteMany volumes, and a web pod on a
# root-owned volume crash-loops until the ownership is fixed.

resource "kubectl_manifest" "media" {
  yaml_body = yamlencode({
    apiVersion = "v1"
    kind       = "PersistentVolumeClaim"
    metadata = {
      name      = local.media_claim
      namespace = local.namespace
      labels    = { "app.kubernetes.io/name" = "prompts-on-the-job", "app.kubernetes.io/component" = "web" }
    }
    spec = {
      accessModes      = ["ReadWriteMany"]
      storageClassName = "sfs-standard"
      # File Storage sizes are whole gigabytes (10^9 bytes): "25G", not "25Gi".
      resources = { requests = { storage = "25G" } }
    }
  })
  wait_for_rollout = false

  # Deleting the claim deletes the uploads (reclaim policy Delete). A
  # destroy of this stage must not do that by accident; staging's teardown
  # removes the claim from the state first (infra/README.md).
  lifecycle {
    prevent_destroy = true
  }
}

resource "terraform_data" "media_permissions" {
  triggers_replace = [kubectl_manifest.media.uid]
  provisioner "local-exec" {
    environment = { KUBECONFIG = local_sensitive_file.kubeconfig.filename }
    command     = "${path.module}/media-permissions.sh ${local.namespace} ${local.media_claim} 999"
  }
}

resource "helm_release" "app" {
  name      = "potj"
  namespace = local.namespace
  chart     = local.charts["prompts-on-the-job"]
  values = [
    file("${local.env_dir}/app.yaml"),
    file(local.municipalities_file),
    yamlencode({
      domain           = var.domain
      imagePullSecrets = [{ name = "registry-pull" }]
      image = {
        server     = { repository = "${var.registry_endpoint}/prompts-on-the-job-server" }
        assets     = { repository = "${var.registry_endpoint}/prompts-on-the-job-assets" }
        embeddings = { repository = "${var.registry_endpoint}/prompts-on-the-job-embeddings" }
        tag        = var.kikos_image_tag
      }
      mcp = {
        image    = { repository = "${var.registry_endpoint}/gomcp", tag = var.mcp_image_tag }
        database = { target = var.postgres.replica_host == "" ? "primary" : "replica" }
      }
      secrets = { existingSecret = "potj-web-secrets" }
      valkey  = { existingSecret = "potj-valkey" }
      web = {
        config = {
          KIK_EMAIL_BACKEND = "django.core.mail.backends.smtp.EmailBackend"
          KIK_EMAIL_HOST    = var.smtp_host
          KIK_EMAIL_PORT    = "587"
          KIK_EMAIL_USER    = var.project_id
          KIK_EMAIL_USE_TLS = "1"
        }
        # Alloy (addons stage) pushes the metrics on to Cockpit.
        otlp = { endpoint = "http://alloy.monitoring.svc.cluster.local:4318" }
      }
      persistence = { existingClaim = local.media_claim }
      postgresql = {
        mode = "external"
        external = merge(
          {
            host     = var.postgres.host
            port     = var.postgres.port
            sslmode  = "verify-full"
            caSecret = "potj-db-ca"
          },
          var.postgres.replica_host == "" ? {} : { replicaHost = var.postgres.replica_host },
        )
      }
      networkPolicy = {
        enabled = true
        gatewayPeers = [{
          namespaceSelector = { matchLabels = { "kubernetes.io/metadata.name" = "traefik" } }
          podSelector       = { matchLabels = { "app.kubernetes.io/name" = "traefik" } }
        }]
        metricsPeers = local.alloy_peers
        egress = {
          otlp     = local.alloy_peers
          database = [{ ipBlock = { cidr = var.private_network_cidr } }]
          # auth.<domain> may be short-circuited from the LB IP to the
          # Traefik pods inside the cluster.
          auth = [{
            to = [{
              namespaceSelector = { matchLabels = { "kubernetes.io/metadata.name" = "traefik" } }
              podSelector       = { matchLabels = { "app.kubernetes.io/name" = "traefik" } }
            }]
            ports = [{ port = 8443, protocol = "TCP" }, { port = 8000, protocol = "TCP" }]
          }]
        }
      }
      chartHash = local.chart_hash["prompts-on-the-job"]
    }),
  ]
  # No wait: on a first install Helm would wait for the Deployments before
  # the post-install setup Job they wait for (README). Helm still waits for
  # the hook Jobs; the rollouts are checked below.
  wait            = false
  timeout         = 1800
  cleanup_on_fail = false
  depends_on      = [helm_release.idm, terraform_data.media_permissions]
}

# --- Post-apply check: rollouts and helm test -----------------------------------

resource "local_sensitive_file" "kubeconfig" {
  filename        = "${path.root}/.kube/config"
  content         = var.kubeconfig_file
  file_permission = "0600"
}

resource "terraform_data" "verify" {
  triggers_replace = [
    helm_release.app.metadata.revision,
    helm_release.idm.metadata.revision,
  ]
  provisioner "local-exec" {
    environment = { KUBECONFIG = local_sensitive_file.kubeconfig.filename }
    command     = <<-EOT
      set -e
      for d in potj-web potj-assets potj-mcp; do
        kubectl -n ${local.namespace} rollout status deployment/$d --timeout=10m
      done
      if kubectl -n ${local.namespace} get deployment/potj-embeddings >/dev/null 2>&1; then
        kubectl -n ${local.namespace} rollout status deployment/potj-embeddings --timeout=10m
      fi
      kubectl -n ${local.namespace} rollout status statefulset/potj-valkey --timeout=5m
      helm test potj -n ${local.namespace} --timeout 5m
    EOT
  }
}
