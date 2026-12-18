# Runbook: upgrade the Django and MCP applications

| | |
| --- | --- |
| **When** | A new release of prompts-on-the-job (server, assets and embeddings images), a new gomcp (potj-mcp) release, or both |
| **Who** | Someone with the environment's CI key and state passphrase; a second person reviews the pull request |
| **Duration** | 30–60 minutes for production, plus about an hour when rehearsing in staging |
| **Impact** | Rolling update, no downtime expected. Migrations run before any new pod starts; if they fail, the old pods keep serving. |
| **Rollback** | Set the previous tags and apply again (see [Rolling back](#rolling-back)), as long as the release's migrations are backwards compatible |

Both applications are one Helm release (`potj`, chart
`charts/prompts-on-the-job`), applied by the OpenTofu `apps` stage. A
version is two values in `infra/envs/<env>/apps/terraform.tfvars`:

```hcl
kikos_image_tag = "0.4.0"  # server, assets and embeddings, always the same release
mcp_image_tag   = "0.1.0"  # gomcp, tested with kikos_image_tag
```

The cluster pulls only from the
environment's own registry (`rg.nl-ams.scw.cloud/potj-<env>`), so each
version is first copied there. Run every command from the root of the
potj-deploy checkout.

## What happens during an apply

1. `tofu apply` upgrades the `potj` release with the new tags.
2. Helm runs the `pre-upgrade` hook Jobs with the **new** server image:
   `potj-db-init` (extensions, schemas, grants), then `potj-setup`
   (`migrate`, `potj_hubs_sync`, `kik_setup`). Helm waits for both.
3. Only when they succeed does Helm update the Deployments. `potj-web`,
   `potj-assets` and `potj-mcp` roll pod by pod; each new web and MCP pod
   first waits until `migrate --check` passes.
4. The `verify` resource waits for the rollouts and runs `helm test`. The
   apply fails if either fails.

During step 3 old and new pods run side by side against the migrated
schema. That is why a release's migrations must be backwards compatible
for one release (expand/contract, plan §4.3).

## 1. Credentials and kubeconfig

Start with the credentials block of the
[setup runbook, step 8](setup.md#8-credentials-for-the-environment), for
the environment you upgrade (`env=staging` or `env=production`), and:

```sh
export KUBECONFIG=~/.kube/potj-$env
```

**Check**: `kubectl -n potj get deploy` lists `potj-web`, `potj-assets`
and `potj-mcp`.

## 2. Pick the versions

What runs now:

```sh
grep _tag infra/envs/$env/apps/terraform.tfvars
kubectl -n potj get deploy -o custom-columns=NAME:.metadata.name,IMAGE:.spec.template.spec.containers[*].image
```

**prompts-on-the-job**: releases are made by release-please; take the
version from the
[releases](https://github.com/prompts-on-the-job/prompts-on-the-job/releases),
without the `v` (`v0.2.1` → `0.2.1`). Read its `CHANGELOG.md` from the
current version to the new one, and look for:

- **migrations**, especially ones that drop or rename columns or tables
  (the contract half of expand/contract). Such a release must not be
  combined with the one that stopped using them;
- **new or changed settings** (`KIK_*`): add them to
  `environments/$env/app.yaml`, or to the chart if they need a Secret;
- **another embedding model**: also follow
  [its runbook](change-embedding-model.md), from step 6;
- **changes to the tables gomcp reads** (prompts in the hub schemas):
  gomcp may need a matching change.

**gomcp** is published from `prompts-on-the-job/potj-mcp` as
`ghcr.io/prompts-on-the-job/potj-mcp:<version>`, its release version without the
`v`. Read its changelog or the commits since the
current version, and look for new environment variables (they go into the
chart's `mcp` section) and for changes to the queries against the Django
tables.

```sh
kikos_image_tag=0.4.0   # prompts-on-the-job, no "v"
mcp_image_tag=0.1.0     # potj-mcp, no "v"
```

**Check**: you can say for this upgrade whether it has migrations, new
settings and gomcp changes. When it contracts the schema, or you are not
sure, plan the staging rehearsal (step 5).

## 3. Copy the images to the registry

Copy the published images, unchanged, into the environment's registry:

```sh
registry=$(tofu -chdir=infra/envs/$env/platform output -raw registry_endpoint)

echo "$SCW_SECRET_KEY" | docker login "${registry%%/*}" -u nologin --password-stdin

copy() {
  docker pull --platform linux/amd64 "ghcr.io/prompts-on-the-job/$1"
  docker tag "ghcr.io/prompts-on-the-job/$1" "$registry/$2"
  docker push "$registry/$2"
}
copy "prompts-on-the-job/server:$kikos_image_tag" "prompts-on-the-job-server:$kikos_image_tag"
copy "prompts-on-the-job/assets:$kikos_image_tag" "prompts-on-the-job-assets:$kikos_image_tag"
copy "prompts-on-the-job/embeddings:$kikos_image_tag" "prompts-on-the-job-embeddings:$kikos_image_tag"
copy "potj-mcp:$mcp_image_tag"                    "gomcp:$mcp_image_tag"
```

Release 0.2.2 and older have no embeddings image: skip it there. With the
first release that has one, also set `embeddings.enabled: true` in
`environments/$env/app.yaml`. An hourly CronJob then makes the embeddings of
the existing prompts; until it has run, a search finds those by their words
only. To run it at once:
`kubectl -n potj create job --from=cronjob/potj-update-embeddings embeddings-now`.
Set it back to `false` when rolling back to 0.2.2 or older.

Skip what is not changing. Tags are never reused: never push a different
image under a tag that is already in the registry.

**Check**: all of them exist in the registry:

```sh
for i in prompts-on-the-job-server:$kikos_image_tag prompts-on-the-job-assets:$kikos_image_tag prompts-on-the-job-embeddings:$kikos_image_tag gomcp:$mcp_image_tag; do
  docker manifest inspect "$registry/$i" >/dev/null && echo "ok      $i" || echo "MISSING $i"
done
```

For a production upgrade rehearsed in staging, copy to both registries
(run this step once per environment, with that environment's key).

## 4. Change the tags

On a branch, set the new values in
`infra/envs/$env/apps/terraform.tfvars` (and any settings from step 2):

```sh
git switch -c upgrade-$env-$kikos_image_tag
sed -i '' -e "s/^kikos_image_tag .*/kikos_image_tag = \"$kikos_image_tag\"/" \
          -e "s/^mcp_image_tag .*/mcp_image_tag   = \"$mcp_image_tag\"/" \
  infra/envs/$env/apps/terraform.tfvars    # GNU sed: -i without ''
tofu -chdir=infra/envs/$env/apps init
tofu -chdir=infra/envs/$env/apps plan
```

**Check**: the plan updates `helm_release.app` in place (the image tags,
plus anything you changed in `app.yaml`) and replaces
`terraform_data.verify`. Nothing else. **Stop** if it wants to change
`idm` or `gateway`, or to destroy anything, and find out why first: the
branch may be behind `main`, or someone applied without committing.

Commit, push and open a pull request. Put in its description the versions
(old → new), what step 2 found, and whether staging is rehearsed.

## 5. Rehearse in staging (when step 2 asks for it)

Staging keeps running, so test the upgrade path from the versions
production runs now:

1. If staging runs other versions than production, set the tags
   production runs now in `infra/envs/staging/apps/terraform.tfvars` on
   your branch, open the pull request and add the label
   `deploy-staging` (infra/README.md "Staging"). The deploy copies the
   images into the staging registry itself.
2. Sign in, create a few prompts, and call a tool through MCP, so the
   migrations have data to work on.
3. Push the new tags to the pull request: it deploys again. Watch it as
   in step 7, or in the deploy run linked from the PR.
4. Check as in step 8.

Commit the staging tags in the same pull request.

**Check**: the upgrade applied without errors and step 8 passes in
staging.

## 6. Back up the database

Production only. Scaleway's daily backups give a 24-hour RPO; a backup
right before the upgrade makes a restore lose minutes instead:

```sh
instance=$(scw rdb instance list name=potj-$env region=nl-ams -o json | jq -r '.[0].id')
scw rdb backup create region=nl-ams instance-id="$instance" database-name=potj \
  name="pre-upgrade-$kikos_image_tag" \
  expires-at="$(date -u -v+30d +%Y-%m-%dT%H:%M:%SZ)" --wait
  # GNU date: date -u -d '+30 days' +%Y-%m-%dT%H:%M:%SZ
```

**Check**: `scw rdb backup list region=nl-ams instance-id="$instance"`
shows `pre-upgrade-<version>` with status `ready`.

## 7. Apply

After the pull request is approved and merged, from an up-to-date `main`:

```sh
git switch main && git pull
tofu -chdir=infra/envs/$env/apps apply
```

Watch it in a second terminal:

```sh
kubectl -n potj get jobs,pods -w
kubectl -n potj logs -f job/potj-setup      # migrations and the hub sync
```

The apply takes 5–15 minutes, depending on the migrations. It ends with
the rollout check and `helm test`.

**Check**: the apply ends with `Apply complete!`, without an error from
`terraform_data.verify`.

## 8. Verify

```sh
domain=$(tofu -chdir=infra/envs/$env/platform output -raw domain)
kubectl -n potj get deploy -o custom-columns=NAME:.metadata.name,IMAGE:.spec.template.spec.containers[*].image
curl -s -o /dev/null -w '%{http_code}\n' https://www.$domain/              # 302, to the sign-in
curl -s https://mcp.$domain/.well-known/oauth-protected-resource | jq .resource
helm -n potj history potj --max 3                                          # last: deployed
```

Then by hand:

- sign in at `https://www.<domain>/` as a test user of a municipality,
  open a few prompts, and try what the changelog says changed;
- connect an MCP client to `https://mcp.<domain>/mcp` and call a tool;
- look for errors from `potj-web` and `potj-mcp` since the upgrade: in
  Cockpit's Grafana, Explore, data source `potj-<env>-logs`, the query
  `{namespace="potj"} |= "ERROR"` (docs/scaleway.md §4.4).

**Check**: all of the above work. Announce the upgrade in the team
channel, with the versions.

## Rolling back

Pick the case that matches.

**The `potj-setup` Job failed** (the apply fails during the upgrade, the
Job's log shows the error). Helm stopped before touching the
Deployments, so the old version is still serving. PostgreSQL runs each
Django migration in a transaction, so a failed migration leaves no half
change. Fix the cause or go back to the old tags (below), and apply again.

**New pods don't become ready, or `helm test` fails.** Go back to the old
tags: revert the merge commit (pull request), check that the plan only
changes the tags back, and apply:

```sh
git revert -m 1 <merge commit>
tofu -chdir=infra/envs/$env/apps apply
```

The old version runs against the migrated schema, which works when the
release's migrations were backwards compatible (step 2). The setup Job
runs again with the old image; `migrate` leaves migrations it doesn't
know alone. Prefer this over `helm rollback`: OpenTofu's state and the
repository then stay in agreement with the cluster.

**The release is stuck in `pending-upgrade`** (the apply was interrupted):
`helm rollback` to the last deployed revision as in
[infra/README.md](../../infra/README.md#recovering-a-stuck-release), then
continue with one of the cases above.

**The data is damaged, or the old version can't run on the new schema.**
This means restoring the backup from step 6, and losing everything written
since. Decide this with the team first. Stop writes
(`kubectl -n potj scale deploy/potj-web deploy/potj-mcp --replicas=0`),
restore `pre-upgrade-<version>` (step 6) in the console (**Managed Databases →
Backups → Restore**), then roll back the tags as above. A full restore
runbook is still to be written
([#4](https://github.com/prompts-on-the-job/potj-deploy/issues/4)).

## Completion checklist

- [ ] Versions, migrations, settings and gomcp compatibility reviewed
- [ ] Images in the environment's registry
- [ ] Pull request reviewed and merged
- [ ] Rehearsed in staging, when step 2 asked for it; staging destroyed
- [ ] Production: `pre-upgrade-<version>` backup ready
- [ ] Apply complete, `helm test` passed
- [ ] Sign-in and an MCP tool call work
- [ ] Upgrade announced
