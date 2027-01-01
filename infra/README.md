# infra: Prompts on the Job on Scaleway

OpenTofu for everything on Scaleway (`nl-ams`), including the Helm
releases. The design is in [../docs/scaleway.md](../docs/scaleway.md).

```text
bootstrap/          projects, state buckets, IAM applications (applied by a human)
modules/            network, kapsule, postgres, edge (LB IPs, DNS, TEM), secrets
stacks/             platform | addons | apps: one per stage, provider-agnostic
envs/<env>/<stage>/ backend, encryption, providers, tfvars; calls stacks/<stage>
versions.yaml       image tags of the applications, for both environments
```

Each stage has its own state, applied in this order:

| Stage | Creates | Needs |
| --- | --- | --- |
| `platform` | VPC, Kapsule, PostgreSQL, LB IPs, DNS, TEM, Secret Manager secrets, Cockpit data sources | `bootstrap` |
| `addons` | Gateway API CRDs, cert-manager + Let's Encrypt, Traefik, ESO, Keycloak operator, Alloy (metrics and logs to Cockpit), Grafana dashboards, namespace `potj` | `platform` state |
| `apps` | ExternalSecrets, `potj-gateway`, `potj-idm`, `potj` releases, rollout check + `helm test` | `addons`, images on ghcr.io |

Requirements: OpenTofu ≥ 1.11, `kubectl` and `helm` on the `PATH` (the
`apps` stage runs them after applying).

## Credentials

`potj exec --env <env>` starts a shell with all of these, from 1Password
([setup step 8](../docs/runbooks/setup.md#8-credentials-for-the-environment)).

| Variable | Used by |
| --- | --- |
| `SCW_ACCESS_KEY`, `SCW_SECRET_KEY` | Scaleway provider and the S3 state backend (`AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` with the same values) |
| `SCW_CONFIG_PATH` | A file that does not exist, so no `scw` CLI profile counts as a second source of credentials, region or zone ([setup runbook](../docs/runbooks/setup.md#3-organisation-api-key), step 3). Region and zone come only from the provider blocks. |
| `GRAFANA_HTTP_HEADERS` | `addons`: signs in to Cockpit's Grafana with the same key, as `{"X-Auth-Token": "<SCW_SECRET_KEY>"}` |
| `TF_VAR_state_passphrase` | State encryption; one passphrase per environment, kept in the password manager and the GitHub environment |
| `TF_VAR_llm_api_key` | `platform`: written to Secret Manager write-only, never stored in the state |

## Municipality lists

The lists of staging and production are in the private repository
[municipalities](https://github.com/prompts-on-the-job/municipalities).
`platform` and `apps` read them from `municipalities/<env>/` in this
checkout, which git ignores. The workflows check them out themselves. On a
workstation, get them before planning, and `git pull` there before every
apply:

```sh
git clone git@github.com:prompts-on-the-job/municipalities.git municipalities
```

Without the list `plan` fails. Never commit values from it here.

## Runbooks

[docs/runbooks](../docs/runbooks/README.md) has the procedures:
the [initial setup](../docs/runbooks/setup.md) (passphrases, bootstrap,
moving the DNS of both domains to Scaleway, the first apply of each stage,
the database spike, images, the Keycloak administrators) and
[upgrading the applications](../docs/runbooks/upgrade-apps.md).

## Deploying an environment

GitHub Actions deploys both environments. A commit on `main` goes to staging
first, and from there, after approval, to production:

```text
merge to main → staging.yaml → deploy.yaml (staging) → production.yaml
              → a reviewer approves → deploy.yaml (production)
```

`deploy.yaml` deploys `platform`, `addons` and `apps` with
`scripts/deploy-stage.sh`, and then checks the public side with
`scripts/smoke.sh`. For each stage the script:

1. makes a plan;
2. stops when the plan deletes or replaces something that holds data or
   identity, such as the database, the cluster or a secret
   (`scripts/protected-changes.jq`). On staging it only warns;
3. stores the plan ([Stored plans](#stored-plans)). Without a stored plan
   nothing is applied;
4. backs up the database a changed release may migrate: `potj` for the
   application, `keycloak` for Keycloak or its operator (kept 30 days, on
   staging 7);
5. applies that plan, and stores the result.

Both environments run the versions in `infra/versions.yaml`. The cluster
pulls the public images from ghcr.io
([docs/interfaces.md](../docs/interfaces.md#images)).

From a workstation, in the shell of `potj exec --env <env>`
([setup step 8](../docs/runbooks/setup.md#8-credentials-for-the-environment);
use this for production only when GitHub Actions can't be used: it skips
staging and the approval):

```sh
for stage in platform addons apps; do scripts/deploy-stage.sh $env $stage; done
scripts/smoke.sh promptsonthejob.dev
```

### Production

`.github/workflows/production.yaml` deploys to `promptsonthejob.nl`. The
Staging workflow starts it for every commit of `main` that passed there. The
run then waits for a reviewer:

- **Approving:** GitHub mails the reviewers. The run's summary shows the
  versions, the changes since the last deploy and the staging run. Then
  *Review deployments* → `production` → *Approve and deploy*. Approve only
  what you have looked at: a pull request can be merged without a review.
- **What is accepted:** a commit of `main`, with the commit of the
  municipality lists it passed in staging with. The Staging workflow records
  that as the commit status `staging/verified`.
- **A newer commit** that passed in staging cancels the runs that still
  wait. After 30 days without approval a run fails.
- **While a pull request holds staging**, `main` is not deployed there, so
  nothing new is offered for production.
- **Stopped on protected resources:** nothing of that stage was applied.
  The log names the resources. If it is intended, run the workflow by hand
  with the same two commits and `allow_replace`, and have it approved.
- **Going back:** revert the change on `main`. When that takes too long, run
  the workflow by hand with an earlier commit that passed in staging, and the
  commit of the lists from the description of its `staging/verified` status.
  Mind the migrations
  ([upgrade runbook](../docs/runbooks/upgrade-apps.md#rolling-back)).

The secrets are in the GitHub environment `production`, which gives them
only to approved jobs of `main`: the same five as for staging.

**Reviewers** are set in the repository settings: Environments →
`production` → Required reviewers (at most six people or teams; one approval
is enough). With a second reviewer, also turn on *Prevent self-review*. Keep
the deployment branch `main`, and *Allow administrators to bypass* off.

### Stored plans

Every plan that is applied is kept, without an end date, in the environment's
private state bucket:

```text
potj-<env>-tfstate/plans/<UTC time>-<run>-<attempt>-<commit>/
  <stage>.tfplan   the plan, encrypted with the state passphrase
  <stage>.json     commits, workflow run, OpenTofu version, SHA-256, result
```

The result is `planned` (stored, not applied), `applying` (still running, or
interrupted), `applied` or `failed`. A stage without changes stores nothing.
The plans hold secrets and the municipality list: don't publish them.

To read one, in the shell of `potj exec --env <env>`:

```sh
export AWS_REGION=nl-ams AWS_ENDPOINT_URL=https://s3.nl-ams.scw.cloud
aws s3 ls s3://potj-$env-tfstate/plans/
aws s3 cp --recursive s3://potj-$env-tfstate/plans/<deploy>/ plan/
git switch --detach <commit>        # the code the plan was made with
tofu -chdir=infra/envs/$env/apps init
tofu -chdir=infra/envs/$env/apps show "$PWD/plan/apps.tfplan"
```

Delete `plan/` afterwards.

### Staging

Staging stays running on a single node (`zones = ["nl-ams-1"]` in
`envs/staging/platform/terraform.tfvars`; costs and alternatives in
docs/scaleway.md §13.2). The workflow `.github/workflows/staging.yaml`
deploys to it:

- **A pull request:** add the label `deploy-staging`. Every push to the
  PR deploys it again, and the PR gets a comment with the result and the
  commit staging runs.
- **One PR at a time:** labelling a second PR takes staging over; the
  first PR loses the label and gets a comment saying so.
- **Stacked PRs:** a PR based on another PR's branch can be deployed too.
  That deploys its head, so the PRs below it as well. A push to a lower PR
  doesn't deploy it again; update the stacked branch for that.
- **`main` otherwise:** a push to `main` (a merged PR) deploys `main`,
  unless an open PR holds staging. Removing the label, closing the PR
  unmerged, or merging it into another branch than `main` gives staging
  back to `main`. To deploy `main` by hand: Actions → Staging → Run
  workflow.
- **Forks:** PRs from forks are refused: they get no credentials.
- **Only deploy-relevant changes:** the workflow starts only for changes
  under `charts/`, `environments/`, `infra/` or `platform/` (Markdown
  aside), to the workflow itself or to the scripts it runs. For a
  PR, GitHub compares the whole PR with its base branch: a PR that
  touches none of these can't deploy or take staging over. A manual run
  always deploys `main`.

Each deploy uses the list on `main` of the private repository. A change to
the lists there starts this workflow. The deploy logs are public, like the
repository: they show which resources change but not the planned values
(`scripts/apply-output.sh`), and the values of the list are masked. Secrets
come from the GitHub environment `staging`: `SCW_ACCESS_KEY`,
`SCW_SECRET_KEY`, `STATE_PASSPHRASE`, `LLM_API_KEY` and
`MUNICIPALITIES_DEPLOY_KEY`.

A full rebuild is rarely needed. To tear it down, destroy the stages in
reverse order, with two extra steps, in the shell of
`potj exec --env staging`:

```sh
# The uploads claim is protected against destroy (prevent_destroy): take
# it out of the state, destroy the stage, then delete the claim, which
# deletes the File Storage behind it.
tofu -chdir=infra/envs/staging/apps state rm module.apps.kubectl_manifest.media
tofu -chdir=infra/envs/staging/apps destroy
kubectl -n potj delete pvc potj-media
# Kapsule does not delete volumes with the cluster: remove any claim
# that is left.
tofu -chdir=infra/envs/staging/addons destroy
kubectl delete pvc --all -A
tofu -chdir=infra/envs/staging/platform destroy
```

Kapsule refuses to delete a cluster's last node pool ("a kapsule cluster
can't have less than 1 nodes"), so the platform destroy stops there.
Deleting the cluster removes that pool, so drop it from the state and
destroy again:

```sh
tofu -chdir=infra/envs/staging/platform state rm 'module.platform.module.kapsule.scaleway_k8s_pool.zone["nl-ams-1"]'
tofu -chdir=infra/envs/staging/platform destroy
# In your own shell: the exec shell has a temporary kubeconfig.
exit
kubectl config delete-context admin@potj-staging
kubectl config delete-cluster potj-staging
kubectl config delete-user potj-staging-admin
```

Use the pool the error names. Afterwards only the two secrets from
bootstrap stay in the project (`eso-credentials`, `smtp-credentials`).
Staging secrets are generated again on every create.

## Onboarding a municipality

See the runbook
[Provision a new municipality](../docs/runbooks/add-municipality.md).

## Recovering a stuck release

An interrupted apply can leave a release in `pending-upgrade`:

```sh
helm --kube-context admin@potj-<env> -n potj history potj
helm --kube-context admin@potj-<env> -n potj rollback potj <last deployed revision>
```

then apply `apps` again.

## Open items (phase 1 spikes)

Settled on staging (2026-12-04):

- PostgreSQL: `potj_admin` may `CREATE EXTENSION vector`, `CREATE
  SCHEMA` and `ALTER DEFAULT PRIVILEGES`; the chart's `GRANT CONNECT` only
  warns. `db-init` and the migrations run.
- `sslmode=verify-full` against the private IP works for the app.
- File Storage works on `BASIC3-X` nodes, also without a `POP2` pool
  (staging runs on a single BASIC3 node). It ignores
  `fsGroup` on ReadWriteMany volumes; the apps stage hands the uploads
  volume to UID 999 (`stacks/apps/media-permissions.sh`).
- Gateway API CRDs install without conflicting with Kapsule's Cilium.
- The ESO Scaleway provider (alpha) syncs all secrets.
- The applications see the client IP behind the load balancer (PROXY
  protocol, 2026-12-10; [docs/scaleway.md](../docs/scaleway.md#client-ip)).

Still open:

- Keycloak with `sslmode=require` until its JDBC URL gets the CA.
