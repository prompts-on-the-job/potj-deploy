# Runbook: upgrade the Django and MCP applications

| | |
| --- | --- |
| **When** | A new release of prompts-on-the-job (server, assets and embeddings images), a new gomcp (potj-mcp) release, or both |
| **Who** | Someone who can merge in this repository; a reviewer of the GitHub environment `production` approves the deploy |
| **Duration** | 30–60 minutes, most of it waiting for the deploys |
| **Impact** | Rolling update, no downtime expected. Migrations run before any new pod starts; if they fail, the old pods keep serving. |
| **Rollback** | Set the previous tags and deploy again (see [Rolling back](#rolling-back)), as long as the release's migrations are backwards compatible |

Both applications are one Helm release (`potj`, chart
`charts/prompts-on-the-job`), applied by the OpenTofu `apps` stage. A
version is two values in `infra/versions.yaml`, for staging and production
together:

```yaml
kikos_image_tag: "0.4.0" # server, assets and embeddings, always the same release
mcp_image_tag: "0.1.0" # gomcp, tested with kikos_image_tag
```

GitHub Actions deploys them, first to staging and after approval to
production ([infra/README.md](../../infra/README.md#deploying-an-environment)).

The cluster pulls the public images from ghcr.io. Run every command from
the root of the potj-deploy checkout.

## What happens during an apply

1. The database is backed up, and OpenTofu upgrades the `potj` release with
   the new tags.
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
the environment you want to look into (`env=staging` or `env=production`).
Only the checks need them, not the deploy. And:

```sh
export KUBECONFIG=~/.kube/potj-$env
```

**Check**: `kubectl -n potj get deploy` lists `potj-web`, `potj-assets`
and `potj-mcp`.

## 2. Pick the versions

What runs now:

```sh
grep _tag infra/versions.yaml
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
  `environments/<env>/app.yaml` of both environments, or to the chart if
  they need a Secret;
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
settings and gomcp changes.

## 3. Check the images

**Check**: all of them are published on ghcr.io:

```sh
for i in prompts-on-the-job/{server,assets,embeddings}:$kikos_image_tag potj-mcp:$mcp_image_tag; do
  docker manifest inspect "ghcr.io/prompts-on-the-job/$i" >/dev/null && echo "ok      $i" || echo "MISSING $i"
done
```

Release 0.2.2 and older have no embeddings image. With the
first release that has one, also set `embeddings.enabled: true` in
`environments/$env/app.yaml`. An hourly CronJob then makes the embeddings of
the existing prompts; until it has run, a search finds those by their words
only. To run it at once:
`kubectl -n potj create job --from=cronjob/potj-update-embeddings embeddings-now`.
Set it back to `false` when rolling back to 0.2.2 or older.

## 4. Change the tags

On a branch, set the new values in `infra/versions.yaml` (and any settings
from step 2):

```sh
git switch -c upgrade-$kikos_image_tag
sed -i '' -e "s/^kikos_image_tag: \"[^\"]*\"/kikos_image_tag: \"$kikos_image_tag\"/" \
          -e "s/^mcp_image_tag: \"[^\"]*\"/mcp_image_tag: \"$mcp_image_tag\"/" \
  infra/versions.yaml    # GNU sed: -i without ''
```

Commit, push and open a pull request. Put in its description the versions
(old → new) and what step 2 found.

**Check**: `git diff origin/main` shows only the tags and the settings you
meant to change.

## 5. Try it in staging

Add the label `deploy-staging` to the pull request
([infra/README.md](../../infra/README.md#staging)). When step 2 found
migrations or you are not sure:

1. before adding the label, sign in to staging, create a few prompts and call
   a tool through MCP, so the migrations have data to work on;
2. after the deploy, check as in step 8.

**Check**: the deploy run is green. Its log should update
`module.apps.helm_release.app` in place and replace
`terraform_data.verify`. **Stop** if it changed `idm` or `gateway`, or
destroyed anything, and find out why first.

## 6. Merge

Merging deploys `main` to staging again. When that passes, a
[Production](https://github.com/prompts-on-the-job/potj-deploy/actions/workflows/production.yaml)
run waits for approval. If another pull request holds staging, it has to give
staging up first.

**Check**: the summary of the waiting run shows the new versions.

## 7. Approve

A reviewer opens the run and approves it: *Review deployments* →
`production` → *Approve and deploy*. The deploy backs up the database `potj`
first (`pre-deploy-<deploy>`, kept 30 days); Scaleway's daily backups alone
would give a 24-hour RPO.

It takes 5–15 minutes, depending on the migrations, and ends with the rollout
check, `helm test` and the smoke test. To watch it in the cluster:

```sh
kubectl -n potj get jobs,pods -w
kubectl -n potj logs -f job/potj-setup      # migrations and the hub sync
```

**Check**: the run is green.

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
change. Fix the cause or go back to the old tags (below), and deploy again.

**New pods don't become ready, or `helm test` fails.** Go back to the old
tags: revert the pull request (*Revert* on its page) and merge that. It goes
through staging and the approval like any change. When production can't wait
for that, run the Production workflow by hand with the previous commit
([infra/README.md](../../infra/README.md#production)), and revert afterwards:
otherwise the next deploy brings the new version back.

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
This means restoring the backup the deploy made, and losing everything written
since. Decide this with the team first. Stop writes
(`kubectl -n potj scale deploy/potj-web deploy/potj-mcp --replicas=0`),
restore `pre-deploy-<deploy>` (step 7) in the console (**Managed Databases →
Backups → Restore**), then roll back the tags as above. A full restore
runbook is still to be written
([#4](https://github.com/prompts-on-the-job/potj-deploy/issues/4)).

## Completion checklist

- [ ] Versions, migrations, settings and gomcp compatibility reviewed
- [ ] Images published on ghcr.io
- [ ] Tried in staging
- [ ] Pull request merged
- [ ] Production run approved and green
- [ ] Sign-in and an MCP tool call work
- [ ] Upgrade announced
