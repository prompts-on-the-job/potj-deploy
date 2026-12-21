#!/usr/bin/env bash
# Non-interactive end-to-end checks against the local deployment (dev-up.sh):
#   1. Keycloak discovery from the host and from a pod (same issuer)
#   2. a token for alice@leiden.test via potj-mcp-test (password grant),
#      with organization "leiden" and audience prompt-gallery-api
#   3. MCP initialize, tools/list and a tool call through the gateway
#   4. the health endpoints of web and the MCP server are not public
#   5. https://www.<domain>/ redirects to the IdM (OIDC)
#   6. with scope prompt:write: audience potj-web-api, the profile claims,
#      and MCP prompt_create answers with a link (skipped when the deployed
#      gomcp has no prompt_create yet). Creates a draft for alice each run.
#
# Usage: scripts/e2e.sh
#   env: NAMESPACE (potj), DOMAIN (potj.localhost), PORT (8443),
#        TRAEFIK_SERVICE (traefik-cluster.haven.svc.cluster.local),
#        CURL_IMAGE (docker.io/curlimages/curl:8.22.0)
set -euo pipefail

namespace="${NAMESPACE:-potj}"
domain="${DOMAIN:-potj.localhost}"
port="${PORT:-8443}"
traefik="${TRAEFIK_SERVICE:-traefik-cluster.haven.svc.cluster.local}"
curl_image="${CURL_IMAGE:-docker.io/curlimages/curl:8.22.0}"
issuer="https://auth.${domain}:${port}/realms/potj"
mcp_url="https://mcp.${domain}:${port}/mcp"
www_url="https://www.${domain}:${port}"

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"; kubectl -n "${namespace}" delete pod potj-e2e-curl --ignore-not-found --wait=false >/dev/null 2>&1 || true' EXIT
failures=0
skipped=0
pass() { printf 'ok    %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*" >&2; failures=$((failures + 1)); }
skip() { printf 'skip  %s\n' "$*"; skipped=$((skipped + 1)); }

# The cluster CA, so host-side curl verifies the gateway's certificates.
kubectl -n "${namespace}" get secret haven-ca -o jsonpath='{.data.ca\.crt}' | base64 -d > "${tmp}/ca.crt"
hcurl() { curl -sS --max-time 20 --cacert "${tmp}/ca.crt" "$@"; }

jwt_payload() {
  local part
  part="$(printf '%s' "$1" | cut -d. -f2 | tr '_-' '/+')"
  while [ $(( ${#part} % 4 )) -ne 0 ]; do part="${part}="; done
  printf '%s' "${part}" | base64 -d 2>/dev/null
}

# --- 1. discovery ----------------------------------------------------------
if hcurl -f "${issuer}/.well-known/openid-configuration" > "${tmp}/disc.json" \
  && [ "$(jq -r .issuer "${tmp}/disc.json")" = "${issuer}" ]; then
  pass "discovery from the host (issuer ${issuer})"
else
  fail "discovery from the host"
fi

# From a pod: curl ignores DNS for *.localhost (RFC 6761), so connect to
# the in-cluster Traefik Service explicitly; Go/Python clients need not.
overrides="$(jq -n --arg image "${curl_image}" '{
  spec: {
    automountServiceAccountToken: false,
    securityContext: {runAsNonRoot: true, runAsUser: 100, seccompProfile: {type: "RuntimeDefault"}},
    containers: [{
      name: "potj-e2e-curl", image: $image, command: ["sleep", "300"],
      securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: ["ALL"]}},
      volumeMounts: [{name: "ca", mountPath: "/ca", readOnly: true}]
    }],
    volumes: [{name: "ca", secret: {secretName: "haven-ca"}}]
  }}')"
kubectl -n "${namespace}" delete pod potj-e2e-curl --ignore-not-found >/dev/null
kubectl -n "${namespace}" run potj-e2e-curl --image="${curl_image}" --restart=Never \
  --overrides="${overrides}" >/dev/null
kubectl -n "${namespace}" wait pod/potj-e2e-curl --for=condition=Ready --timeout=2m >/dev/null
pod_issuer="$(kubectl -n "${namespace}" exec potj-e2e-curl -- \
  curl -sSf --max-time 20 --cacert /ca/ca.crt --connect-to "::${traefik}:" \
  "${issuer}/.well-known/openid-configuration" | jq -r .issuer || true)"
if [ "${pod_issuer}" = "${issuer}" ]; then
  pass "discovery from a pod (same issuer)"
else
  fail "discovery from a pod: got '${pod_issuer}'"
fi

# --- 2. token --------------------------------------------------------------
token="$(hcurl -f "${issuer}/protocol/openid-connect/token" \
  --data-urlencode grant_type=password \
  --data-urlencode client_id=potj-mcp-test \
  --data-urlencode username=alice@leiden.test \
  --data-urlencode password=test \
  --data-urlencode 'scope=openid prompt:read organization' | jq -r '.access_token // empty' || true)"
if [ -n "${token}" ]; then
  pass "token for alice@leiden.test (potj-mcp-test)"
  claims="$(jwt_payload "${token}")"
  if printf '%s' "${claims}" | jq -e '.organization == "leiden"' >/dev/null; then
    pass "organization claim is the string \"leiden\""
  else
    fail "organization claim: $(printf '%s' "${claims}" | jq -c .organization)"
  fi
  if printf '%s' "${claims}" | jq -e '.aud | if type == "string" then [.] else . end | index("prompt-gallery-api") != null' >/dev/null; then
    pass "audience prompt-gallery-api"
  else
    fail "audience: $(printf '%s' "${claims}" | jq -c .aud)"
  fi
  # potj-web-api only comes with prompt:write, which was not asked for.
  if printf '%s' "${claims}" | jq -e '.aud | if type == "string" then [.] else . end | index("potj-web-api") == null' >/dev/null; then
    pass "no audience potj-web-api without prompt:write"
  else
    fail "audience potj-web-api without prompt:write: $(printf '%s' "${claims}" | jq -c .aud)"
  fi
else
  fail "token for alice@leiden.test"
fi

# --- 3. MCP ----------------------------------------------------------------
# Streamable HTTP: answers are JSON or one SSE event; take the data line.
# MCP_TOKEN (default: the token above) and MCP_MAX_TIME (seconds) may be
# set for one call.
mcp_post() {  # mcp_post <json> [session]
  local args=(-D "${tmp}/headers" -H "Authorization: Bearer ${MCP_TOKEN:-${token}}"
    -H 'Content-Type: application/json'
    -H 'Accept: application/json, text/event-stream'
    -H 'MCP-Protocol-Version: 2025-06-18')
  if [ -n "${2:-}" ]; then args+=(-H "Mcp-Session-Id: $2"); fi
  if [ -n "${MCP_MAX_TIME:-}" ]; then args+=(--max-time "${MCP_MAX_TIME}"); fi
  hcurl "${args[@]}" --data "$1" "${mcp_url}" | sed -n -e 's/^data: //p' -e t -e '/^{/p'
}
mcp_initialize() {  # prints the session id; empty when initialize failed
  local init
  init="$(mcp_post '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"potj-e2e","version":"1"}}}' || true)"
  printf '%s' "${init}" | jq -e '.result.serverInfo' >/dev/null 2>&1 || return 0
  sed -n 's/^[Mm]cp-[Ss]ession-[Ii]d: *\([^[:space:]]*\).*/\1/p' "${tmp}/headers" | tr -d '\r'
}
unauth="$(hcurl -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
  --data '{}' "${mcp_url}" || true)"
if [ "${unauth}" = 401 ]; then pass "MCP without token: 401"; else fail "MCP without token: ${unauth}"; fi
if [ -n "${token}" ]; then
  init="$(mcp_post '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"potj-e2e","version":"1"}}}' || true)"
  session="$(sed -n 's/^[Mm]cp-[Ss]ession-[Ii]d: *\([^[:space:]]*\).*/\1/p' "${tmp}/headers" | tr -d '\r')"
  if printf '%s' "${init}" | jq -e '.result.serverInfo' >/dev/null 2>&1; then
    pass "MCP initialize ($(printf '%s' "${init}" | jq -r '.result.serverInfo.name'))"
    mcp_post '{"jsonrpc":"2.0","method":"notifications/initialized"}' "${session}" >/dev/null || true
    tools="$(mcp_post '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' "${session}" || true)"
    if printf '%s' "${tools}" | jq -e '.result.tools[] | select(.name == "prompt_search")' >/dev/null 2>&1; then
      pass "MCP tools/list: $(printf '%s' "${tools}" | jq -r '[.result.tools[].name] | join(", ")')"
    else
      fail "MCP tools/list: ${tools}"
    fi
    call="$(mcp_post '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"prompt_search","arguments":{"query":"","categories":[],"tags":[],"featured":false,"offset":0,"batch_size":10}}}' "${session}" || true)"
    if printf '%s' "${call}" | jq -e '.result and (.result.isError | not)' >/dev/null 2>&1; then
      pass "MCP tools/call prompt_search (organization leiden)"
    else
      fail "MCP tools/call prompt_search: ${call}"
    fi
  else
    fail "MCP initialize: ${init}"
  fi
fi

# --- 4. public paths -------------------------------------------------------
code="$(hcurl -o /dev/null -w '%{http_code}' "${mcp_url%/mcp}/.well-known/oauth-protected-resource" || true)"
if [ "${code}" = 200 ]; then pass "MCP metadata through the gateway"; else fail "MCP metadata: ${code}"; fi
for url in "${www_url}/livez" "${www_url}/healthz" "${mcp_url%/mcp}/healthz" "${mcp_url%/mcp}/readyz" \
  "${mcp_url%/mcp}/metrics"; do
  code="$(hcurl -o /dev/null -w '%{http_code}' "${url}" || true)"
  if [ "${code}" = 404 ]; then pass "${url} is not public"; else fail "${url}: ${code}, not 404"; fi
done
code="$(hcurl -o /dev/null -w '%{http_code}' "http://www.${domain}:8080/" || true)"
if [ "${code}" = 301 ]; then pass "HTTP redirects to HTTPS"; else fail "HTTP -> HTTPS redirect: ${code}"; fi

# --- 5. OIDC redirect ------------------------------------------------------
url="${www_url}/"
found=""
for _ in 1 2 3 4 5; do
  next="$(hcurl -o /dev/null -w '%{redirect_url}' -b "${tmp}/cookies" -c "${tmp}/cookies" "${url}" || true)"
  [ -n "${next}" ] || break
  case "${next}" in
    "${issuer}/"*) found="${next}"; break ;;
  esac
  url="${next}"
done
if [ -n "${found}" ]; then
  pass "www redirects to the IdM (${found%%\?*})"
else
  fail "www did not redirect to ${issuer} (last: ${url})"
fi

# --- 6. prompt:write and prompt_create ------------------------------------
wtoken="$(hcurl -f "${issuer}/protocol/openid-connect/token" \
  --data-urlencode grant_type=password \
  --data-urlencode client_id=potj-mcp-test \
  --data-urlencode username=alice@leiden.test \
  --data-urlencode password=test \
  --data-urlencode 'scope=openid prompt:read prompt:write organization' | jq -r '.access_token // empty' || true)"
if [ -n "${wtoken}" ]; then
  pass "token for alice@leiden.test with prompt:write"
  claims="$(jwt_payload "${wtoken}")"
  if printf '%s' "${claims}" | jq -e '(.scope | split(" ") | index("prompt:write") != null)
      and (.aud | if type == "string" then [.] else . end | index("potj-web-api") != null and index("prompt-gallery-api") != null)' >/dev/null; then
    pass "scope prompt:write, audiences potj-web-api and prompt-gallery-api"
  else
    fail "prompt:write token: scope $(printf '%s' "${claims}" | jq -c .scope), aud $(printf '%s' "${claims}" | jq -c .aud)"
  fi
  # The website creates a first-time user from these.
  if printf '%s' "${claims}" | jq -e '(.email | type == "string") and (.email_verified | type == "boolean")
      and (.given_name | type == "string") and (.family_name | type == "string") and (.name | type == "string")
      and .organization == "leiden"' >/dev/null; then
    pass "access token has email, email_verified, given_name, family_name, name, organization"
  else
    fail "access token profile claims: $(printf '%s' "${claims}" | jq -c '{email, email_verified, given_name, family_name, name, organization}')"
  fi
  wsession="$(MCP_TOKEN="${wtoken}" mcp_initialize || true)"
  if [ -z "${wsession}" ]; then
    fail "MCP initialize with the prompt:write token"
  else
    MCP_TOKEN="${wtoken}" mcp_post '{"jsonrpc":"2.0","method":"notifications/initialized"}' "${wsession}" >/dev/null || true
    tools="$(MCP_TOKEN="${wtoken}" mcp_post '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' "${wsession}" || true)"
    if ! printf '%s' "${tools}" | jq -e '.result.tools' >/dev/null 2>&1; then
      fail "MCP tools/list with the prompt:write token: ${tools}"
    elif ! printf '%s' "${tools}" | jq -e '.result.tools[] | select(.name == "prompt_create")' >/dev/null; then
      skip "MCP prompt_create: the deployed gomcp has no such tool"
    else
      # Save fills in the summary, tags and category with the model: allow
      # for several model calls.
      call="$(MCP_TOKEN="${wtoken}" MCP_MAX_TIME=150 mcp_post '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"prompt_create","arguments":{"title":"e2e: samenvatten","body":"Vat de onderstaande tekst samen in drie korte zinnen, in eenvoudige taal.\n\n[tekst]"}}}' "${wsession}" || true)"
      link="$(printf '%s' "${call}" | jq -r '
        select(.result and (.result.isError | not)) | .result
        | (.structuredContent.link // (.content[]? | select(.type == "text") | .text | fromjson? | .link)) // empty' 2>/dev/null | head -n 1 || true)"
      case "${link}" in
        "${www_url}/"*) pass "MCP tools/call prompt_create: ${link}" ;;
        *) fail "MCP tools/call prompt_create: ${call}" ;;
      esac
    fi
  fi
else
  fail "token for alice@leiden.test with prompt:write"
fi

echo
if [ "${skipped}" -gt 0 ]; then
  echo "${skipped} check(s) skipped"
fi
if [ "${failures}" -eq 0 ]; then
  echo "All checks passed"
else
  echo "${failures} check(s) failed" >&2
  exit 1
fi
