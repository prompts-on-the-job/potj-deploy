# infra: Prompts on the Job on Scaleway

OpenTofu for everything on Scaleway (`nl-ams`), including the Helm
releases. The design is in [../docs/scaleway.md](../docs/scaleway.md).

```text
bootstrap/          projects, state buckets, IAM applications (applied by a human)
modules/            network, kapsule, postgres, edge (LB IPs, DNS, TEM), secrets
stacks/             platform | addons | apps: one per stage, provider-agnostic
envs/<env>/<stage>/ backend, encryption, providers, tfvars; calls stacks/<stage>
```

Each stage has its own state, applied in this order:

| Stage | Creates | Needs |
| --- | --- | --- |
| `platform` | VPC, Kapsule, PostgreSQL, LB IPs, DNS, TEM, registry, Secret Manager secrets, Cockpit data sources | `bootstrap` |
| `addons` | Gateway API CRDs, cert-manager + Let's Encrypt, Traefik, ESO, Keycloak operator, Alloy (metrics and logs to Cockpit), Grafana dashboards, namespace `potj` | `platform` state |
| `apps` | ExternalSecrets, `potj-gateway`, `potj-idm`, `potj` releases, rollout check + `helm test` | `addons`, images in the registry |

Requirements: OpenTofu ≥ 1.11, `kubectl` and `helm` on the `PATH` (the
`apps` stage runs them after applying).

## Credentials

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
checkout, which git ignores. Get them before planning, and `git pull` there
before every apply:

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

## Applying an environment

```sh
export SCW_CONFIG_PATH="$HOME/.config/scw/none.yaml"
export SCW_ACCESS_KEY=... SCW_SECRET_KEY=...
export AWS_ACCESS_KEY_ID=$SCW_ACCESS_KEY AWS_SECRET_ACCESS_KEY=$SCW_SECRET_KEY
export GRAFANA_HTTP_HEADERS="{\"X-Auth-Token\": \"$SCW_SECRET_KEY\"}"
export TF_VAR_state_passphrase=... TF_VAR_llm_api_key=...
for stage in platform addons apps; do
  tofu -chdir=infra/envs/production/$stage init
  tofu -chdir=infra/envs/production/$stage apply
done
```

`apps` needs the images in the environment's registry
(`rg.nl-ams.scw.cloud/potj-<env>/{prompts-on-the-job-server,prompts-on-the-job-assets,gomcp}`)
with the tags in `envs/<env>/apps/terraform.tfvars`.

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

Each deploy applies `platform`, copies the images named in
`envs/staging/apps/terraform.tfvars` into the staging registry when they
aren't there, then applies `addons` and `apps`
(`scripts/staging-apply.sh`), with the list on `main` of the private
repository. A change to the list doesn't start a deploy: run the workflow by
hand. The deploy logs are public, like the repository: they show which
resources change but not the planned values (`scripts/apply-output.sh`), and
the values of the list are masked. Secrets come from the GitHub
environment `staging`: `SCW_ACCESS_KEY`, `SCW_SECRET_KEY`,
`STATE_PASSPHRASE`, `LLM_API_KEY` and `MUNICIPALITIES_DEPLOY_KEY`.

From a workstation, with the credentials of
[setup step 8](../docs/runbooks/setup.md#8-credentials-for-the-environment):

```sh
for stage in platform addons apps; do scripts/staging-apply.sh $stage; done
scripts/e2e.sh   # against promptsonthejob.dev
```

A full rebuild is rarely needed. To tear it down, destroy the stages in
reverse order, with two extra steps:

```sh
export KUBECONFIG=~/.kube/potj-staging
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
rm ~/.kube/potj-staging
```

Use the pool the error names. Afterwards only the three secrets from
bootstrap stay in the project (`eso-credentials`, `registry-pull`,
`smtp-credentials`). Staging secrets are generated again on every create.

## Onboarding a municipality

See the runbook
[Provision a new municipality](../docs/runbooks/add-municipality.md).

## Recovering a stuck release

An interrupted apply can leave a release in `pending-upgrade`:

```sh
helm -n potj history potj
helm -n potj rollback potj <last deployed revision>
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
