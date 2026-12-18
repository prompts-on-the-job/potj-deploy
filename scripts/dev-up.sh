#!/usr/bin/env bash
# Deploy Prompts on the Job on the local haven-container k3d cluster:
# operators -> namespace + CA -> images -> potj-gateway -> potj-idm -> app.
# The images are the published ones named in environments/local/app.yaml;
# nothing is built here. They are public: pulled with the local docker and
# imported into k3d. They are linux/amd64 only: on Apple silicon the docker VM
# needs amd64 emulation (Rosetta in Docker Desktop or colima --vz-rosetta).
# The cluster itself comes from haven-container (scripts/cluster-up.sh).
#
# Usage: scripts/dev-up.sh
#   env: NAMESPACE (potj), KUBE_CONTEXT (k3d-haven), K3D_CLUSTER (haven),
#        SKIP_PULL (unset),
#        SKIP_OPERATORS (unset), POD_SECURITY (restricted),
#        LLM_API_KEY / LLM_BASE_URL / LLM_MODEL (optional, for the assistant)
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
env_dir="${root}/environments/local"
namespace="${NAMESPACE:-potj}"
context="${KUBE_CONTEXT:-k3d-haven}"
pod_security="${POD_SECURITY:-restricted}"

current="$(kubectl config current-context)"
if [ "${current}" != "${context}" ]; then
  echo "kubectl context is '${current}', expected '${context}' (set KUBE_CONTEXT to override)" >&2
  exit 1
fi

step() { printf '\n==> %s\n' "$*"; }

step "Checking the haven-container cluster"
kubectl get gatewayclass traefik >/dev/null \
  || { echo "GatewayClass traefik missing: is haven-container up to date?" >&2; exit 1; }
kubectl -n haven get secret haven-ca-root >/dev/null \
  || { echo "Secret haven/haven-ca-root missing: is haven-container installed?" >&2; exit 1; }

if [ -z "${SKIP_OPERATORS:-}" ]; then
  step "Operators: CloudNativePG, Keycloak"
  "${root}/platform/cnpg/install.sh"
  "${root}/platform/keycloak-operator/install.sh"
fi

step "Namespace ${namespace} (pod security: ${pod_security})"
kubectl create namespace "${namespace}" --dry-run=client -o yaml | kubectl apply -f -
kubectl label namespace "${namespace}" --overwrite \
  "pod-security.kubernetes.io/enforce=${pod_security}" \
  "pod-security.kubernetes.io/warn=restricted" \
  "pod-security.kubernetes.io/audit=restricted"

step "CA: haven/haven-ca-root -> ${namespace}/haven-ca"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT
kubectl -n haven get secret haven-ca-root -o jsonpath='{.data.ca\.crt}' | base64 -d > "${tmp}/ca.crt"
kubectl -n "${namespace}" create secret generic haven-ca \
  --from-file=ca.crt="${tmp}/ca.crt" --dry-run=client -o yaml | kubectl apply -f -

if [ -z "${SKIP_PULL:-}" ]; then
  step "Images: pull and import into k3d"
  # The application images exactly as the chart renders them.
  # (A while loop, not mapfile: macOS ships bash 3.2.)
  images=()
  while IFS= read -r image; do
    images+=("${image}")
  done < <(
    helm template potj "${root}/charts/prompts-on-the-job" \
      --values "${env_dir}/app.yaml" --values "${env_dir}/municipalities.yaml" \
      | sed -n 's/^ *image: *"\{0,1\}\(ghcr\.io\/prompts-on-the-job\/[^"]*\)"\{0,1\} *$/\1/p' \
      | sort -u
  )
  for image in "${images[@]}"; do
    docker pull --platform linux/amd64 "${image}"
  done
  k3d image import -c "${K3D_CLUSTER:-haven}" "${images[@]}"
fi

step "potj-gateway"
helm upgrade --install potj-gateway "${root}/charts/potj-gateway" \
  --namespace "${namespace}" \
  --values "${env_dir}/gateway.yaml" \
  --wait --timeout 5m

step "potj-idm (Keycloak + realm)"
# The post-install/post-upgrade hook Job waits for Keycloak and applies the
# realm; Helm waits for it.
helm upgrade --install potj-idm "${root}/charts/potj-idm" \
  --namespace "${namespace}" \
  --values "${env_dir}/idm.yaml" \
  --values "${env_dir}/municipalities.yaml" \
  --wait --timeout 20m
kubectl -n "${namespace}" wait keycloak/potj-idm --for=condition=Ready --timeout=10m

step "prompts-on-the-job"
# Optional LLM settings, via a private values file (not on the command line).
llm_values="${tmp}/llm.yaml"
: > "${llm_values}"
chmod 600 "${llm_values}"
{
  if [ -n "${LLM_API_KEY:-}" ]; then
    printf 'secrets:\n  llmApiKey: %s\n' "$(printf '%s' "${LLM_API_KEY}" | jq -R .)"
  fi
  if [ -n "${LLM_BASE_URL:-}${LLM_MODEL:-}" ]; then
    printf 'web:\n  config:\n'
    [ -n "${LLM_BASE_URL:-}" ] && printf '    KIK_LLM_BASE_URL: %s\n' "$(printf '%s' "${LLM_BASE_URL}" | jq -R .)"
    [ -n "${LLM_MODEL:-}" ] && printf '    KIK_LLM_MODEL: %s\n' "$(printf '%s' "${LLM_MODEL}" | jq -R .)"
  fi
} >> "${llm_values}"

# No --wait: on a first install Helm waits for the Deployments *before* it
# runs post-install hooks, but the web/mcp pods wait (wait-migrations) for
# the post-install setup Job. Helm still waits for the hook Jobs; the
# rollouts are checked below.
helm upgrade --install potj "${root}/charts/prompts-on-the-job" \
  --namespace "${namespace}" \
  --values "${env_dir}/app.yaml" \
  --values "${env_dir}/municipalities.yaml" \
  --values "${llm_values}" \
  --timeout 30m
for deploy in potj-web potj-assets potj-mcp; do
  kubectl -n "${namespace}" rollout status "deployment/${deploy}" --timeout=10m
done
if kubectl -n "${namespace}" get deployment/potj-embeddings >/dev/null 2>&1; then
  kubectl -n "${namespace}" rollout status deployment/potj-embeddings --timeout=10m
fi
kubectl -n "${namespace}" rollout status statefulset/potj-valkey --timeout=5m

step "Done"
cat <<MSG
  https://www.potj.localhost:8443/
  https://mcp.potj.localhost:8443/mcp
  https://auth.potj.localhost:8443/admin/  (bootstrap admin: kubectl -n ${namespace} get secret potj-idm-bootstrap-admin -o jsonpath='{.data.password}' | base64 -d)
Trust the cluster CA once per cluster: scripts/trust-ca.sh
Checks: helm test potj -n ${namespace}; scripts/e2e.sh
MSG
