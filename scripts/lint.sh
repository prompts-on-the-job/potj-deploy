#!/usr/bin/env bash
# Static checks, the same as CI (.github/workflows/lint.yaml):
#   helm lint --strict, helm template, kubeconform (with CRD schemas),
#   ShellCheck, markdownlint-cli2 (when installed or npx is available).
#
# Usage: scripts/lint.sh
#   env: KUBERNETES_VERSION (1.34.0, kubeconform schemas), SKIP_MARKDOWN
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "${root}"
k8s_version="${KUBERNETES_VERSION:-1.34.0}"
out="$(mktemp -d)"
trap 'rm -rf "${out}"' EXIT

step() { printf '\n==> %s\n' "$*"; }

# name chart values...
renders=(
  "local-gateway charts/potj-gateway environments/local/gateway.yaml"
  "local-idm charts/potj-idm environments/local/idm.yaml environments/local/municipalities.yaml"
  "local-app charts/prompts-on-the-job environments/local/app.yaml environments/local/municipalities.yaml"
  "prod-gateway charts/potj-gateway environments/production/gateway.example.yaml"
  "prod-idm charts/potj-idm environments/production/idm.example.yaml environments/production/municipalities.example.yaml"
  "prod-app charts/prompts-on-the-job environments/production/app.example.yaml environments/production/municipalities.example.yaml"
)

step "helm lint --strict / helm template"
for entry in "${renders[@]}"; do
  read -r -a parts <<<"${entry}"
  name="${parts[0]}"
  chart="${parts[1]}"
  args=()
  for f in "${parts[@]:2}"; do args+=(--values "${f}"); done
  echo "-- ${name}"
  helm lint --strict "${chart}" "${args[@]}" --namespace potj >/dev/null
  helm template "potj-${name}" "${chart}" "${args[@]}" --namespace potj > "${out}/${name}.yaml"
done

# The real lists too, not only the ones rendered above: slugs, and
# administrators in their municipality's emailDomains.
step "municipality lists"
for list in environments/*/municipalities*.yaml; do
  echo "-- ${list}"
  helm template x charts/prompts-on-the-job --values environments/local/app.yaml \
    --values "${list}" --show-only templates/setup/municipalities.yaml >/dev/null
done

step "values.schema.json rejects what it must"
expect_fail() {
  local what="$1"; shift
  if helm template x "$@" >/dev/null 2>&1; then
    echo "schema/template accepted: ${what}" >&2
    exit 1
  fi
  echo "-- rejects ${what}"
}
expect_fail "production app without KIK_OS_SECRET_KEY" charts/prompts-on-the-job --set domain=example.org
expect_fail "external mode without replicaHost" charts/prompts-on-the-job \
  -f environments/production/app.example.yaml --set postgresql.external.replicaHost=
expect_fail "an invalid municipality slug" charts/prompts-on-the-job \
  -f environments/local/app.yaml --set 'municipalities[0].slug=Bad_Slug' --set 'municipalities[0].name=x'
expect_fail "municipality administrators that are not a list" charts/prompts-on-the-job \
  -f environments/local/app.yaml \
  --set 'municipalities[0].slug=x' --set 'municipalities[0].name=x' \
  --set 'municipalities[0].administrators=a@example.org'
for address in example.org a..b@example.org; do
  expect_fail "administrator ${address}: not an e-mail address" charts/prompts-on-the-job \
    -f environments/local/app.yaml \
    --set 'municipalities[0].slug=x' --set 'municipalities[0].name=x' \
    --set 'municipalities[0].emailDomains[0]=example.org' \
    --set "municipalities[0].administrators[0]=${address}"
done
expect_fail "an administrator listed twice" charts/prompts-on-the-job \
  -f environments/local/app.yaml \
  --set 'municipalities[0].slug=x' --set 'municipalities[0].name=x' \
  --set 'municipalities[0].emailDomains[0]=example.org' \
  --set 'municipalities[0].administrators={a@example.org,A@example.org}'
for address in a@other.example a@sub.example.org a@notexample.org; do
  expect_fail "administrator ${address} outside emailDomains [example.org]" charts/prompts-on-the-job \
    -f environments/local/app.yaml \
    --set 'municipalities[0].slug=x' --set 'municipalities[0].name=x' \
    --set 'municipalities[0].emailDomains[0]=example.org' \
    --set "municipalities[0].administrators[0]=${address}"
done
expect_fail "gateway without a GatewayClass" charts/potj-gateway --set domain=example.org
prod_idm=(charts/potj-idm -f environments/production/idm.example.yaml
  -f environments/production/municipalities.example.yaml)
expect_fail "idp.extraScopes that is not a list" "${prod_idm[@]}" \
  --set 'municipalities[0].idp.extraScopes=groups'
expect_fail "an idp.extraScopes entry with a space" "${prod_idm[@]}" \
  --set 'municipalities[0].idp.extraScopes[0]=a b'
if ! helm template x "${prod_idm[@]}" --set 'municipalities[0].idp.extraScopes[0]=groups' \
  | grep -q 'defaultScope: openid email profile groups$'; then
  echo "idp.extraScopes not added to the IdP's defaultScope" >&2
  exit 1
fi
echo "-- adds idp.extraScopes to the IdP's defaultScope"

step "kubeconform (Kubernetes ${k8s_version})"
schemas="${out}/schemas"
mkdir -p "${schemas}"
# Keycloak: schema from the vendored (pinned) CRD when PyYAML is available;
# otherwise the datreeio CRDs-catalog below.
if python3 -c 'import yaml' 2>/dev/null; then
  python3 - "${schemas}" platform/keycloak-operator/manifests/*-v1.yml <<'PY'
import json, sys, yaml
out = sys.argv[1]
for path in sys.argv[2:]:
    crd = yaml.safe_load(open(path))
    kind = crd["spec"]["names"]["kind"].lower()
    for v in crd["spec"]["versions"]:
        schema = v["schema"]["openAPIV3Schema"]
        json.dump(schema, open(f"{out}/{kind}_{v['name']}.json", "w"))
PY
else
  echo "PyYAML missing: Keycloak CRs checked against the CRDs-catalog schema"
fi
kubeconform -strict -summary \
  -kubernetes-version "${k8s_version}" \
  -schema-location default \
  -schema-location "${schemas}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json" \
  -schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json' \
  "${out}"/*.yaml

step "shellcheck"
shellcheck scripts/*.sh platform/*/install.sh

if [ -z "${SKIP_MARKDOWN:-}" ]; then
  step "markdownlint"
  if command -v markdownlint-cli2 >/dev/null 2>&1; then
    markdownlint-cli2 "**/*.md"
  elif command -v npx >/dev/null 2>&1; then
    npx --yes markdownlint-cli2@0.24.1 "**/*.md"
  else
    echo "markdownlint-cli2 not found; skipped"
  fi
fi

echo
echo "All checks passed"
