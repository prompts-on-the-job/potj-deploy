#!/usr/bin/env bash
# Deploy one OpenTofu stage of staging or production, non-interactively:
#   1. plan into a file
#   2. stop when the plan deletes or replaces something that holds data or
#      identity (scripts/protected-changes.jq); staging only warns
#   3. store the plan in the environment's state bucket, under plans/
#   4. back up the database a changed release migrates
#   5. apply that plan, and store the result next to it
# Used by .github/workflows/deploy.yaml; works from a workstation too, with
# the credentials of docs/runbooks/setup.md step 8.
#
# Usage: scripts/deploy-stage.sh staging|production platform|addons|apps
#   env: DEPLOY_ID      groups the stages of one deploy in plans/
#                       (default: the time and the commit)
#        ALLOW_REPLACE  true: skip the stop of step 2
# Needs the private municipality lists in municipalities/ (infra/README.md).
# In GitHub Actions, whose logs are public, the planned values are left out.
#   Writes the stage's result to $GITHUB_STEP_SUMMARY when set.
set -euo pipefail

usage="usage: $0 staging|production platform|addons|apps"
environment="${1:?${usage}}"
stage="${2:?${usage}}"
case "${environment}/${stage}" in
  staging/platform | staging/addons | staging/apps) ;;
  production/platform | production/addons | production/apps) ;;
  *) echo "${usage}" >&2; exit 2 ;;
esac

root="$(cd "$(dirname "$0")/.." && pwd)"
dir="${root}/infra/envs/${environment}/${stage}"
bucket="potj-${environment}-tfstate"
commit="$(git -C "${root}" rev-parse HEAD)"
deploy_id="${DEPLOY_ID:-$(date -u +%Y%m%dT%H%M%SZ)-local-${commit:0:12}}"
work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT
plan="${work}/${stage}.tfplan"
changes="${work}/changes.json"
log="${work}/log"

# Cockpit's Grafana (addons) takes the Scaleway key as a header.
export GRAFANA_HTTP_HEADERS="{\"X-Auth-Token\": \"${SCW_SECRET_KEY:?}\"}"

show=(cat)
[ -z "${GITHUB_ACTIONS:-}" ] || show=("${root}/scripts/apply-output.sh")

summary() {
  [ -n "${GITHUB_STEP_SUMMARY:-}" ] || return 0
  {
    echo "### ${stage}"
    echo
    echo '```text'
    grep -E '^(Plan:|No changes\.|Apply complete!|Error:)' "${log}" || echo "(no summary line)"
    echo '```'
  } >> "${GITHUB_STEP_SUMMARY}"
}

# store FILE: copy it to the deploy's directory in the bucket.
store() {
  # Object Storage does not support the CLI's default checksums.
  AWS_REQUEST_CHECKSUM_CALCULATION=when_required \
    AWS_RESPONSE_CHECKSUM_VALIDATION=when_required \
    aws s3 cp --only-show-errors --region nl-ams \
    --endpoint-url https://s3.nl-ams.scw.cloud \
    "$1" "s3://${bucket}/plans/${deploy_id}/$(basename "$1")"
}

# store_result RESULT: describe the stored plan, without its contents.
store_result() {
  jq -n \
    --arg environment "${environment}" --arg stage "${stage}" --arg result "$1" \
    --arg commit "${commit}" \
    --arg municipalities "$(git -C "${root}/municipalities" rev-parse HEAD)" \
    --arg run "${GITHUB_RUN_ID:+${GITHUB_SERVER_URL:-}/${GITHUB_REPOSITORY:-}/actions/runs/${GITHUB_RUN_ID}}" \
    --arg tofu "$(tofu version -json | jq -r .terraform_version)" \
    --arg sha256 "$(shasum -a 256 "${plan}" | cut -d' ' -f1)" \
    '{environment: $environment, stage: $stage, result: $result,
      time: (now | todate), commit: $commit, municipalities_commit: $municipalities,
      run: $run, tofu_version: $tofu, plan_sha256: $sha256}' \
    > "${work}/${stage}.json"
  store "${work}/${stage}.json"
}

# --- 1. plan ---------------------------------------------------------------
tofu -chdir="${dir}" init -input=false -no-color >/dev/null
set +e
tofu -chdir="${dir}" plan -out="${plan}" -detailed-exitcode \
  -input=false -no-color -lock-timeout=10m 2>&1 | tee "${log}" | "${show[@]}"
status="${PIPESTATUS[0]}"
set -e
case "${status}" in
  0) summary; echo "${stage}: nothing to apply"; exit 0 ;;
  2) ;;
  *) summary; exit "${status}" ;;
esac

# --- 2. guard --------------------------------------------------------------
# The JSON has every value in plain text: keep only addresses and actions.
tofu -chdir="${dir}" show -json "${plan}" \
  | jq '{resource_changes: [.resource_changes[]? | {address, type, index, change: {actions: .change.actions}}]}' \
  > "${changes}"
protected="$(jq -r -f "${root}/scripts/protected-changes.jq" "${changes}")"
if [ -n "${protected}" ]; then
  echo "This plan deletes or replaces resources that hold data or identity:"
  printf '%s\n' "${protected}"
  if [ "${environment}" = staging ]; then
    echo "::warning::The ${stage} plan deletes or replaces protected resources. Production stops on this, unless started with allow_replace."
  elif [ "${ALLOW_REPLACE:-}" != true ]; then
    echo "::error::Nothing of ${stage} was applied. If this is intended, start the Production workflow by hand with allow_replace (infra/README.md \"Production\")."
    summary
    exit 1
  fi
fi

# --- 3. store --------------------------------------------------------------
store "${plan}"
store_result planned
echo "Plan stored in s3://${bucket}/plans/${deploy_id}/${stage}.tfplan"

# --- 4. back up ------------------------------------------------------------
databases="$(jq -r -f "${root}/scripts/backup-databases.jq" "${changes}")"
for database in ${databases}; do
  "${root}/scripts/backup-database.sh" "${environment}" "${database}" "pre-deploy-${deploy_id}"
done

# --- 5. apply --------------------------------------------------------------
store_result applying
set +e
tofu -chdir="${dir}" apply -input=false -no-color -lock-timeout=10m "${plan}" 2>&1 \
  | tee -a "${log}" | "${show[@]}"
status="${PIPESTATUS[0]}"
set -e
summary
if [ "${status}" -eq 0 ]; then store_result applied; else store_result failed; fi
exit "${status}"
