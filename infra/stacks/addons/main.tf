# The addons stage (docs/scaleway.md §2): what the charts expect from the
# cluster. Gateway API CRDs, cert-manager + Let's Encrypt ClusterIssuer,
# Traefik (GatewayClass traefik behind the reserved LB IPs), External
# Secrets Operator + ClusterSecretStore, Keycloak operator, Alloy, the
# Grafana dashboards, and the potj namespace. Providers are configured by the caller.

terraform {
  required_providers {
    scaleway      = { source = "scaleway/scaleway" }
    helm          = { source = "hashicorp/helm" }
    kubernetes    = { source = "hashicorp/kubernetes" }
    kubectl       = { source = "alekc/kubectl" }
    kustomization = { source = "kbst/kustomization" }
    grafana       = { source = "grafana/grafana" }
  }
}

locals {
  repo_root = abspath("${path.module}/../../..")
}

# --- Gateway API CRDs ---------------------------------------------------------

data "kustomization_build" "gateway_api" {
  path = "${local.repo_root}/platform/gateway-api"
}

resource "kustomization_resource" "gateway_api" {
  for_each = data.kustomization_build.gateway_api.ids
  manifest = data.kustomization_build.gateway_api.manifests[each.value]
}

# --- cert-manager ----------------------------------------------------------------

resource "helm_release" "cert_manager" {
  name             = "cert-manager"
  namespace        = "cert-manager"
  create_namespace = true
  repository       = "https://charts.jetstack.io"
  chart            = "cert-manager"
  version          = var.chart_versions.cert_manager
  values = [yamlencode({
    crds = { enabled = true, keep = true }
    config = {
      apiVersion = "controller.config.cert-manager.io/v1alpha1"
      kind       = "ControllerConfiguration"
      gatewayAPI = { enabled = true }
    }
  })]
  depends_on = [kustomization_resource.gateway_api]
}

# HTTP-01 through the installation's Gateway (potj-gateway's HTTP listener).
resource "kubectl_manifest" "letsencrypt" {
  yaml_body = yamlencode({
    apiVersion = "cert-manager.io/v1"
    kind       = "ClusterIssuer"
    metadata   = { name = "letsencrypt" }
    spec = {
      acme = {
        server              = var.acme_server
        email               = var.acme_email
        privateKeySecretRef = { name = "letsencrypt-account" }
        solvers = [{
          http01 = {
            gatewayHTTPRoute = {
              parentRefs = [{
                name        = "potj"
                namespace   = var.app_namespace
                kind        = "Gateway"
                sectionName = "http"
              }]
            }
          }
        }]
      }
    }
  })
  depends_on = [helm_release.cert_manager]
}

# --- Traefik -----------------------------------------------------------------------

locals {
  traefik_entrypoint = {
    # Read the client's address from the load balancer's PROXY protocol
    # header; from any other peer the header is ignored. The load balancer and
    # the nodes are in the Private Network, pods are not.
    # forwardedHeaders.trustedIPs stays empty, so Traefik drops the
    # X-Forwarded-* headers clients send.
    proxyProtocol = { trustedIPs = [var.private_network_cidr] }
    # Long enough for the load balancer to notice that a node lost its Traefik.
    transport = { lifeCycle = { requestAcceptGraceTimeout = "15s" } }
  }
}

resource "helm_release" "traefik" {
  name             = "traefik"
  namespace        = "traefik"
  create_namespace = true
  repository       = "https://traefik.github.io/charts"
  chart            = "traefik"
  version          = var.chart_versions.traefik
  values = [yamlencode({
    deployment          = { replicas = 2 }
    podDisruptionBudget = { enabled = true, minAvailable = 1 }
    topologySpreadConstraints = [{
      maxSkew           = 1
      topologyKey       = "topology.kubernetes.io/zone"
      whenUnsatisfiable = "ScheduleAnyway"
      labelSelector     = { matchLabels = { "app.kubernetes.io/name" = "traefik" } }
    }]
    ingressClass = { enabled = false }
    providers = {
      kubernetesIngress = { enabled = false }
      kubernetesCRD     = { enabled = false }
      # Gateway listeners use the entrypoint ports: 8000 (web), 8443 (websecure).
      kubernetesGateway = { enabled = true }
    }
    gatewayClass = { enabled = true, name = "traefik" }
    gateway      = { enabled = false }
    ports = {
      web       = local.traefik_entrypoint
      websecure = local.traefik_entrypoint
    }
    service = {
      annotations = {
        "service.beta.kubernetes.io/scw-loadbalancer-zone"              = var.lb_zone
        "service.beta.kubernetes.io/scw-loadbalancer-type"              = "LB-S"
        "service.beta.kubernetes.io/scw-loadbalancer-ip-ids"            = join(",", var.lb_ip_ids)
        "service.beta.kubernetes.io/scw-loadbalancer-flexible-ip-types" = "ipv4,ipv6"
        # Tell Traefik the client's address. Without proxyProtocol in
        # traefik_entrypoint this breaks all traffic.
        "service.beta.kubernetes.io/scw-loadbalancer-proxy-protocol-v2" = "true"
        # Only send traffic to nodes that run Traefik (externalTrafficPolicy).
        "service.beta.kubernetes.io/scw-loadbalancer-health-check-from-service" = "true"
        "service.beta.kubernetes.io/scw-loadbalancer-health-check-delay"        = "2s"
        "service.beta.kubernetes.io/scw-loadbalancer-health-check-max-retries"  = "2"
      }
      spec = {
        type           = "LoadBalancer"
        ipFamilyPolicy = "PreferDualStack"
        # Cluster can replace the load balancer's address with one that
        # Traefik does not trust.
        externalTrafficPolicy = "Local"
      }
    }
  })]
  depends_on = [kustomization_resource.gateway_api]
}

# --- External Secrets Operator -------------------------------------------------

resource "helm_release" "external_secrets" {
  name             = "external-secrets"
  namespace        = "external-secrets"
  create_namespace = true
  repository       = "https://charts.external-secrets.io"
  chart            = "external-secrets"
  version          = var.chart_versions.external_secrets
  values           = [yamlencode({ installCRDs = true })]
}

# The ESO API key, written by infra/bootstrap into Secret Manager.
data "scaleway_secret_version" "eso" {
  secret_name = "eso-credentials"
  project_id  = var.project_id
  revision    = "latest_enabled"
}

resource "kubernetes_secret_v1" "eso" {
  metadata {
    name      = "scaleway-credentials"
    namespace = helm_release.external_secrets.namespace
  }
  data = {
    access-key = jsondecode(base64decode(data.scaleway_secret_version.eso.data)).access_key
    secret-key = jsondecode(base64decode(data.scaleway_secret_version.eso.data)).secret_key
  }
}

resource "kubectl_manifest" "secret_store" {
  yaml_body = yamlencode({
    apiVersion = "external-secrets.io/v1"
    kind       = "ClusterSecretStore"
    metadata   = { name = "scaleway" }
    spec = {
      provider = {
        scaleway = {
          region    = var.region
          projectId = var.project_id
          accessKey = { secretRef = { name = "scaleway-credentials", namespace = "external-secrets", key = "access-key" } }
          secretKey = { secretRef = { name = "scaleway-credentials", namespace = "external-secrets", key = "secret-key" } }
        }
      }
    }
  })
  depends_on = [helm_release.external_secrets, kubernetes_secret_v1.eso]
}

# --- Keycloak operator (vendored manifests, as platform/keycloak-operator/install.sh) ---

resource "kubernetes_namespace_v1" "keycloak_operator" {
  metadata {
    name = "keycloak-operator"
  }
}

data "kustomization_build" "keycloak_operator" {
  path = "${local.repo_root}/platform/keycloak-operator"
}

resource "kustomization_resource" "keycloak_operator_crds" {
  for_each = data.kustomization_build.keycloak_operator.ids_prio[0]
  manifest = data.kustomization_build.keycloak_operator.manifests[each.value]
}

resource "kustomization_resource" "keycloak_operator" {
  for_each   = setunion(data.kustomization_build.keycloak_operator.ids_prio[1], data.kustomization_build.keycloak_operator.ids_prio[2])
  manifest   = data.kustomization_build.keycloak_operator.manifests[each.value]
  depends_on = [kubernetes_namespace_v1.keycloak_operator, kustomization_resource.keycloak_operator_crds]
}

# --- Alloy: the metrics of gomcp and the web pods, and every pod's log, to Cockpit (also Haven's log aggregation) ---

locals {
  alloy_config = join("\n", [
    templatefile("${path.module}/metrics.alloy", {
      app_namespace = var.app_namespace
      push_url      = var.metrics_push_url
    }),
    templatefile("${path.module}/logs.alloy", {
      push_url = var.logs_push_url
    }),
  ])
}

resource "kubernetes_namespace_v1" "monitoring" {
  metadata {
    name = "monitoring"
    labels = {
      "pod-security.kubernetes.io/enforce" = "restricted"
      "pod-security.kubernetes.io/warn"    = "restricted"
      "pod-security.kubernetes.io/audit"   = "restricted"
    }
  }
}

resource "kubectl_manifest" "cockpit_token" {
  yaml_body = yamlencode({
    apiVersion = "external-secrets.io/v1"
    kind       = "ExternalSecret"
    metadata   = { name = "cockpit-token", namespace = kubernetes_namespace_v1.monitoring.metadata[0].name }
    spec = {
      refreshInterval = "1h"
      secretStoreRef  = { kind = "ClusterSecretStore", name = "scaleway" }
      target          = { name = "cockpit-token", creationPolicy = "Owner" }
      data = [
        { secretKey = "token", remoteRef = { key = "name:cockpit-push-token" } },
        { secretKey = "logs-token", remoteRef = { key = "name:cockpit-logs-token" } },
      ]
    }
  })
  wait_for_rollout = false
  depends_on       = [kubectl_manifest.secret_store]
}

resource "helm_release" "alloy" {
  name       = "alloy"
  namespace  = kubernetes_namespace_v1.monitoring.metadata[0].name
  repository = "https://grafana.github.io/helm-charts"
  chart      = "alloy"
  version    = var.chart_versions.alloy
  values = [yamlencode({
    crds = { create = false }
    # One replica: two would push every sample and log line twice.
    controller = {
      type     = "deployment"
      replicas = 1
      volumes = {
        extra = [
          { name = "data", emptyDir = {} },
          { name = "cockpit-token", secret = { secretName = "cockpit-token" } },
        ]
      }
    }
    # Without the sidecar the chart restarts Alloy when its configuration changes.
    configReloader = { enabled = false }
    global = {
      podSecurityContext = {
        runAsNonRoot   = true
        runAsUser      = 473
        runAsGroup     = 473
        fsGroup        = 473
        seccompProfile = { type = "RuntimeDefault" }
      }
    }
    alloy = {
      configMap       = { content = local.alloy_config }
      storagePath     = "/var/lib/alloy/data"
      enableReporting = false
      # OTLP over HTTP: the web pods push their metrics here (metrics.alloy).
      extraPorts = [{ name = "otlp-http", port = 4318, targetPort = 4318, protocol = "TCP" }]
      securityContext = {
        allowPrivilegeEscalation = false
        readOnlyRootFilesystem   = true
        capabilities             = { drop = ["ALL"] }
      }
      resources = {
        requests = { cpu = "50m", memory = "192Mi" }
        limits   = { memory = "512Mi" }
      }
      mounts = {
        extra = [
          { name = "data", mountPath = "/var/lib/alloy/data" },
          { name = "cockpit-token", mountPath = "/etc/cockpit", readOnly = true },
        ]
      }
    }
    # Finding pods and reading their logs, in every namespace; nothing else.
    # Both lists end up in one ClusterRole; the chart breaks on an empty one.
    rbac = {
      rules        = [{ apiGroups = [""], resources = ["pods"], verbs = ["get", "list", "watch"] }]
      clusterRules = [{ apiGroups = [""], resources = ["pods/log"], verbs = ["get"] }]
    }
    # http://alloy.monitoring.svc.cluster.local:4318. The chart always adds
    # Alloy's own port (12345) to the Service; the network policy keeps it closed.
    service = { enabled = true }
    # Only the web pods reach Alloy, on the OTLP port; and the kubelet's probe.
    networkPolicy = {
      enabled     = true
      policyTypes = ["Ingress"]
      ingress = [{
        from = [{
          namespaceSelector = { matchLabels = { "kubernetes.io/metadata.name" = var.app_namespace } }
          podSelector       = { matchLabels = { "app.kubernetes.io/component" = "web" } }
        }]
        ports = [{ port = 4318, protocol = "TCP" }]
      }]
    }
  })]
  depends_on = [kubectl_manifest.cockpit_token, kubernetes_namespace_v1.app]
}

# --- Dashboards in Cockpit's Grafana ----------------------------------------------

resource "grafana_folder" "potj" {
  uid   = "potj"
  title = "Prompts on the Job"
}

resource "grafana_dashboard" "this" {
  for_each    = fileset("${path.module}/dashboards", "*.json")
  folder      = grafana_folder.potj.uid
  config_json = file("${path.module}/dashboards/${each.key}")
  # Git is the source: replace what was changed in Grafana.
  overwrite = true
}

# --- The application namespace ---------------------------------------------------

resource "kubernetes_namespace_v1" "app" {
  metadata {
    name = var.app_namespace
    labels = {
      "pod-security.kubernetes.io/enforce" = "restricted"
      "pod-security.kubernetes.io/warn"    = "restricted"
      "pod-security.kubernetes.io/audit"   = "restricted"
    }
  }
}
