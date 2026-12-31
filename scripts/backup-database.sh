#!/usr/bin/env bash
# Back up one database of the environment's managed PostgreSQL and wait until
# the backup is ready. Kept 30 days, in staging 7.
#
# Usage: scripts/backup-database.sh staging|production DATABASE NAME
#   env: SCW_SECRET_KEY
set -euo pipefail

usage="usage: $0 staging|production DATABASE NAME"
environment="${1:?${usage}}"
database="${2:?${usage}}"
name="${3:?${usage}}"
api=https://api.scaleway.com/rdb/v1/regions/nl-ams
days=30
[ "${environment}" != staging ] || days=7

# The key goes through a file descriptor, not the command line.
scw_api() {
  curl -sS --fail-with-body --max-time 30 --retry 3 \
    -H @<(printf 'X-Auth-Token: %s\n' "${SCW_SECRET_KEY:?}") \
    -H 'Content-Type: application/json' "$@"
}

instance="$(scw_api "${api}/instances?name=potj-${environment}" \
  | jq -r --arg name "potj-${environment}" '.instances[] | select(.name == $name) | .id')"
[ -n "${instance}" ] || { echo "no database instance potj-${environment}" >&2; exit 1; }

backup="$(jq -n --arg instance "${instance}" --arg database "${database}" --arg name "${name}" \
    --argjson days "${days}" \
    '{instance_id: $instance, database_name: $database, name: $name, expires_at: (now + $days * 86400 | todate)}' \
  | scw_api --data @- "${api}/backups" | jq -r .id)"
echo "Backing up the database ${database} (${name})"

for _ in $(seq 180); do
  status="$(scw_api "${api}/backups/${backup}" | jq -r .status)"
  case "${status}" in
    ready) echo "Backup of ${database} is ready"; exit 0 ;;
    error | deleting) echo "backup of ${database}: ${status}" >&2; exit 1 ;;
  esac
  sleep 10
done
echo "backup of ${database} not ready after 30 minutes" >&2
exit 1
