#!/usr/bin/env bash
# Checks of a deployed environment from the internet, without credentials:
# certificates, the sign-in, and what must not be public. `helm test` covers
# the health of the pods from inside the cluster; scripts/e2e.sh signs in,
# but only on the local cluster.
#
# Usage: scripts/smoke.sh DOMAIN      for example promptsonthejob.dev
#   env: SMOKE_TIMEOUT (900): seconds to keep trying; the first certificates
#        and DNS records of a new environment take a while
set -euo pipefail

domain="${1:?usage: $0 DOMAIN}"
deadline=$((SECONDS + ${SMOKE_TIMEOUT:-900}))
issuer="https://auth.${domain}/realms/potj"
www="https://www.${domain}"
mcp="https://mcp.${domain}"

get() { curl -sS --max-time 20 "$@"; }
code() { get -o /dev/null -w '%{http_code}' "$@"; }

is_issuer() { [ "$(get -f "${issuer}/.well-known/openid-configuration" | jq -r .issuer)" = "${issuer}" ]; }
is_code() { local want="$1"; shift; [ "$(code "$@")" = "${want}" ]; }
signs_in() {
  local url="${www}/" next jar
  jar="$(mktemp)"
  for _ in 1 2 3 4 5; do
    next="$(get -o /dev/null -w '%{redirect_url}' -b "${jar}" -c "${jar}" "${url}")" || break
    case "${next}" in
      "${issuer}/"*) rm -f "${jar}"; return 0 ;;
      "") break ;;
    esac
    url="${next}"
  done
  rm -f "${jar}"
  return 1
}

# check DESCRIPTION COMMAND...: try until it passes or the time is up.
failures=0
check() {
  local what="$1" error; shift
  while ! error="$("$@" 2>&1)"; do
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      printf 'FAIL  %s %s\n' "${what}" "${error}" >&2
      failures=$((failures + 1))
      return 0
    fi
    sleep 10
  done
  printf 'ok    %s\n' "${what}"
}

check "Keycloak discovery (issuer ${issuer})" is_issuer
check "${www}/ leads to the sign-in" signs_in
check "MCP metadata" is_code 200 "${mcp}/.well-known/oauth-protected-resource"
check "MCP without a token: 401" is_code 401 -X POST -H 'Content-Type: application/json' --data '{}' "${mcp}/mcp"
for url in "${www}/livez" "${www}/healthz" "${mcp}/healthz" "${mcp}/readyz" "${mcp}/metrics"; do
  check "${url} is not public" is_code 404 "${url}"
done
check "HTTP redirects to HTTPS" is_code 301 "http://www.${domain}/"

if [ "${failures}" -gt 0 ]; then
  echo "${failures} check(s) failed" >&2
  exit 1
fi
echo "All checks passed"
