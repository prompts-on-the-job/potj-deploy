# Runbook: initial setup on Scaleway

| | |
| --- | --- |
| **When** | Once, for an empty Scaleway organisation. Steps 8–14 set up each environment, staging included. |
| **Who** | Someone who owns the Scaleway organisation and has admin rights on `prompts-on-the-job/potj-deploy` |
| **Duration** | About half a day. Most of it is waiting for DNS, the cluster and the first certificates. |
| **Impact** | None: nothing runs yet. Step 6 changes the name servers of both domains, which affects anything else they serve today. |
| **Result** | Production running on `promptsonthejob.nl`, staging ready to create on `promptsonthejob.dev` |

It assumes `promptsonthejob.nl` and `promptsonthejob.dev` are registered at
another registrar and only their DNS moves to Scaleway. Day-to-day use is
in [infra/README.md](../../infra/README.md); the design is in
[docs/scaleway.md](../scaleway.md).

Run every command from the root of the potj-deploy checkout. Each step ends
with a **Check**; don't go on until it passes.

## 1. Prerequisites

- **Accounts**:
  - a Scaleway organisation, as its owner (or with IAM rights);
  - access to the registrar of both domains (name servers, DNSSEC);
  - admin rights on `prompts-on-the-job/potj-deploy`;
  - an API key for the language model.
- **Tools**: OpenTofu ≥ 1.11, `kubectl`, `helm`, Go, Docker (or Colima;
  only to copy images), `gh`, `jq`, `dig`, the 1Password CLI `op`, and the
  [Scaleway CLI](https://github.com/scaleway/scaleway-cli) `scw`. On macOS:

  ```sh
  brew install opentofu kubectl helm go gh jq scw 1password-cli
  ```

## 2. Passphrases

State encryption uses one passphrase per state file family. Make three and
put them in the team's password manager **before** anything else: a lost
passphrase makes that state unreadable.

```sh
openssl rand -base64 32   # bootstrap
openssl rand -base64 32   # production
openssl rand -base64 32   # staging
```

**Check**: all three are in the password manager.

## 3. Organisation API key

In the Scaleway console: **IAM → API keys → Generate API key**, for your own
user, with *preferred project* left at the default. The organisation ID is
under **Organization → Settings**.

Credentials come from environment variables only, and region and zone
only from the `provider "scaleway"` blocks. Don't run `scw init` for this,
and keep OpenTofu (and `scw`) away from any existing CLI profile:

```sh
# A file that does not exist: no profile, so no second source for
# credentials, region or zone.
export SCW_CONFIG_PATH="$HOME/.config/scw/none.yaml"
export SCW_ACCESS_KEY=... SCW_SECRET_KEY=...
export SCW_DEFAULT_ORGANIZATION_ID=...
```

Don't set `SCW_DEFAULT_REGION` or `SCW_DEFAULT_ZONE` either. When a
setting comes from more than one source (a `config.yaml` profile,
environment variables, the provider block), the Scaleway provider warns
"Multiple variable sources detected" and picks one. With a profile that
holds another key, that may not be the key you meant. `scw` commands below
pass `region=nl-ams` themselves.

**Check**: `scw account project list` lists the organisation's default
project.

You delete this key in step 17; later changes run with the per-environment
CI keys.

## 4. Check the IAM permission sets

`infra/bootstrap/main.tf` names the permission sets of the three IAM
applications (`local.applications`). Check that each name exists:

```sh
scw iam permission-set list -o json | jq -r '.[].name' | sort > /tmp/sets
for s in AllProductsFullAccess SecretManagerReadOnly SecretManagerSecretAccess \
         TransactionalEmailEmailApiCreate; do
  grep -qx "$s" /tmp/sets && echo "ok      $s" || echo "MISSING $s"
done
```

Replace a missing one with the closest name from the list (for SMTP: the
set that allows sending e-mail through TEM) and commit the change.

**Check**: every line says `ok`.

## 5. Bootstrap

`infra/bootstrap/main.tf` already has the `backend "s3"` block for its
final home. For this first apply the bucket does not exist yet, so comment
the block out (keep the text for later in this step):

```sh
export TF_VAR_state_passphrase='<bootstrap passphrase>'
tofu -chdir=infra/bootstrap init
tofu -chdir=infra/bootstrap apply
```

This creates the projects `potj-production` and `potj-staging`, a state
bucket in each, and the IAM applications. The ESO and SMTP keys
go straight into each project's Secret Manager. Then:

```sh
tofu -chdir=infra/bootstrap output project_ids
tofu -chdir=infra/bootstrap output -json ci_credentials | jq .
```

1. Put each project ID into `project_id` in
   `infra/envs/<env>/platform/terraform.tfvars`, and commit.
2. Keep the CI credentials for steps 7 and 8.
3. Subscribe each project to Transactional Email's free `essential`
   offer (300 e-mails a month included). The provider has no resource for
   this, and without it creating the TEM domain fails with "No active
   offer subscription for the project":

   ```sh
   for id in $(tofu -chdir=infra/bootstrap output -json project_ids | jq -r '.[]'); do
     scw tem offer-subscriptions update name=essential project-id=$id region=fr-par
   done
   ```

4. Move the bootstrap state into the production bucket.

   Object Storage looks buckets up in the **preferred project of the API
   key**. Your organisation key's preferred project is the default
   project, so it gets `403 Forbidden` on `potj-production-tfstate`. The
   backend therefore uses the production CI key (preferred project
   `potj-production`) through the `AWS_*` variables, while the provider
   keeps your organisation key in `SCW_*`. Export it **before** restoring
   the backend block (`tofu output` stops working until the migration):

   ```sh
   export AWS_ACCESS_KEY_ID=$(tofu -chdir=infra/bootstrap output -json ci_credentials | jq -r .production.access_key)
   export AWS_SECRET_ACCESS_KEY=$(tofu -chdir=infra/bootstrap output -json ci_credentials | jq -r .production.secret_key)
   ```

   Then uncomment the `backend "s3"` block and migrate:

   ```sh
   tofu -chdir=infra/bootstrap init -migrate-state
   ```

   Delete the local `terraform.tfstate*` files in `infra/bootstrap`. Every
   later run of `bootstrap` needs the same split: `SCW_*` = organisation
   key, `AWS_*` = production CI key.

**Check**: `tofu -chdir=infra/bootstrap plan` reads the state from the
bucket and shows no changes, and `git status` shows no state files.

## 6. Move DNS to Scaleway

Each domain becomes an external zone in **its own** project:
`promptsonthejob.nl` in `potj-production`, `promptsonthejob.dev` in
`potj-staging`. OpenTofu writes the records, but it needs the zones to
exist. For each domain:

1. **Before switching**: if DNSSEC is on at the registrar, turn it off
   (remove the DS record) and wait for the DS TTL to pass. A DS record that
   doesn't match Scaleway's keys makes the domain unresolvable.
2. Anything else the domain serves today (mail, other hosts) has to be
   recreated in the Scaleway zone first, or it stops working when the name
   servers change. OpenTofu only manages `www`, `mcp`, `auth`, the apex, a
   CAA record and the TEM mail records.
3. In the Scaleway console, switch to the domain's project, open
   **Domains and DNS → Add external domain**, enter the domain and follow
   the console's validation step.
4. At the registrar, set the domain's name servers to the ones the console
   shows (normally `ns0.dom.scw.cloud` and `ns1.dom.scw.cloud`).

This can take from minutes to a day, depending on the old NS TTLs. Steps
7–8 can go ahead meanwhile; step 9 needs the zones active.

**Check**: the zone is active in the console, and

```sh
dig +short NS promptsonthejob.nl
dig +short NS promptsonthejob.dev
```

shows Scaleway's name servers.

The zones stay when staging is destroyed: they are not managed by
OpenTofu. Each external zone costs about €5/month (§13 of the plan).

## 7. GitHub

Create two environments in the repository settings, `production` and
`staging`, each with these secrets:

| Secret | Value |
| --- | --- |
| `SCW_ACCESS_KEY`, `SCW_SECRET_KEY` | The environment's CI key from step 5 |
| `STATE_PASSPHRASE` | The environment's passphrase from step 2 |
| `LLM_API_KEY` | The language model key |
| `MUNICIPALITIES_DEPLOY_KEY` | The private half of a read-only deploy key of the private repository `prompts-on-the-job/municipalities` |

Make a deploy key for each environment on a workstation, and delete the
files afterwards:

```sh
env=production   # and again with env=staging
ssh-keygen -t ed25519 -N '' -C potj-deploy-$env -f municipalities-key
gh repo deploy-key add municipalities-key.pub -R prompts-on-the-job/municipalities --title potj-deploy-$env
gh secret set MUNICIPALITIES_DEPLOY_KEY -R prompts-on-the-job/potj-deploy --env $env < municipalities-key
rm municipalities-key municipalities-key.pub
```

Protect `production` (Settings → Environments → `production`):

- **Required reviewers**: the people who may approve a deploy;
- **Allow administrators to bypass configured protection rules**: off;
- **Deployment branches and tags**: *Selected branches*, with only `main`.
  Without this a workflow on any branch could ask for the secrets.

A merge in `municipalities` starts the Staging workflow here. For that, make
a [fine-grained token](https://github.com/settings/personal-access-tokens/new)
with resource owner `prompts-on-the-job`, only the repository `potj-deploy`
and only the permission *Actions: read and write*, and store it there:

```sh
gh secret set POTJ_DEPLOY_TOKEN -R prompts-on-the-job/municipalities
```

It expires: put the date in the team's calendar. When it has expired, the
`Deploy` job in `municipalities` fails.

**Check**: both environments list five secrets, and
`gh api repos/prompts-on-the-job/potj-deploy/environments/production` shows
the reviewers, `"can_admins_bypass": false` and a deployment branch policy.

## 8. Credentials for the environment

From here on everything runs with the environment's CI key, not your
organisation key. The other runbooks start here too.

Install the command line tool of this repository. It needs Go, and does the
day-to-day tasks of these runbooks:

```sh
go install ./cmd/potj     # into $(go env GOPATH)/bin; again after a git pull
```

Run it from this checkout. It takes the credentials from 1Password, with the
[1Password CLI](https://developer.1password.com/docs/cli/) `op`. Once per
environment, make an item `potj-deploy staging` or `potj-deploy production`
with these fields (the names have to match):

| Field | Value |
| --- | --- |
| `access-key`, `secret-key` | The environment's CI key from step 5 |
| `state-passphrase` | The environment's passphrase from step 2 |
| `llm-api-key` | The language model key |
| `organization-id` | The organisation ID, as in step 3; `scw` needs it |

If the items are not in your default vault, set `POTJ_OP_VAULT` to the name of
the vault. Without 1Password, set `SCW_ACCESS_KEY`, `SCW_SECRET_KEY`,
`SCW_DEFAULT_ORGANIZATION_ID`, `TF_VAR_state_passphrase` and
`TF_VAR_llm_api_key` yourself: when a Scaleway key is set, `potj` uses only the
variables.

For commands of other programs, such as `tofu` and `scw`, start a shell that
has the credentials:

```sh
potj exec --env production     # or staging; leave it with exit
```

In that shell `$env` and `$project_id` are set, and `kubectl` and `helm` use
the cluster of that environment, whatever your current context is.

**Check**: `potj doctor --env production` shows no `FAIL`. Before step 9 or
the first deploy there is no cluster yet, so only that check may fail.

## Deploy from GitHub (instead of steps 9–14)

From here on GitHub Actions does the work. It does steps 9–11 and 14 below
in one go; do those by hand only when an environment can't be deployed from
GitHub.

1. Pick the versions (step 12) and the settings (step 13), and merge them.
2. The Staging workflow deploys `main` to staging. When it passes, the run
   [Production](https://github.com/prompts-on-the-job/potj-deploy/actions/workflows/production.yaml)
   waits for approval. **Approving the first run creates production, and its
   costs** (docs/scaleway.md §13.1).

Expect 45–60 minutes for a new environment: the cluster, node pools and
database take 15–25 of them, Keycloak and the migrations 10–20. If a run
fails halfway, fix the cause and use *Re-run failed jobs*: stages that are
done change nothing. A first install of a release that failed is replaced,
which the deploy refuses: run the workflow by hand with `allow_replace`.

**Check**: the run is green, its smoke test included. Then add the cluster to
your `~/.kube/config`, as the context `admin@potj-<env>`:

```sh
potj kubeconfig --env production     # or staging
```

Go on with step 15.

## 9. Platform

Get the municipality lists first
([infra/README.md](../../infra/README.md#municipality-lists)). Run steps 9–14
in the shell of `potj exec` ([step 8](#8-credentials-for-the-environment)).

```sh
tofu -chdir=infra/envs/$env/platform init
tofu -chdir=infra/envs/$env/platform apply
```

Expect 15–25 minutes (cluster, node pools, database). Then add the cluster to
your `~/.kube/config`, and start the shell again so that it knows the cluster:

```sh
potj kubeconfig --env $env
exit
potj exec --env production     # or staging
```

**Check**:

```sh
kubectl get nodes -L topology.kubernetes.io/zone   # Ready, one per zone
dig +short www.promptsonthejob.nl                  # the reserved LB IP
```

The TEM domain needs its DNS records verified by Scaleway before mail
goes out; check its status in the console (**Transactional Email →
Domains**). It usually turns valid within an hour; step 14 needs it.

## 10. Spike: check the database assumptions

Before installing anything that depends on them, check the open
PostgreSQL items from
[infra/README.md](../../infra/README.md#open-items-phase-1-spikes) with a
throw-away pod. The secrets come from Secret Manager:

```sh
secret() { scw secret version access-by-path secret-name="$1" secret-path=/potj revision=latest_enabled region=nl-ams project-id="$project_id" -o json | jq -r .data | base64 -d; }
admin=$(secret potj-db-admin)
host=$(tofu -chdir=infra/envs/$env/platform output -json postgres | jq -r .host)

kubectl run psql-check --rm -it --restart=Never --image=docker.io/library/postgres:17 \
  --env=PGHOST="$host" --env=PGDATABASE=potj --env=PGSSLMODE=require \
  --env=PGUSER="$(jq -r .username <<<"$admin")" \
  --env=PGPASSWORD="$(jq -r .password <<<"$admin")" \
  -- psql -v ON_ERROR_STOP=0 -c '
    CREATE EXTENSION IF NOT EXISTS vector;
    CREATE SCHEMA IF NOT EXISTS spike_check;
    ALTER DEFAULT PRIVILEGES FOR ROLE potj_admin GRANT SELECT ON TABLES TO potj_mcp;
    GRANT USAGE ON SCHEMA spike_check TO potj_app, potj_mcp;
    GRANT CONNECT ON DATABASE potj TO potj_app;
    DROP SCHEMA spike_check;'
```

**Check**: every statement succeeds. `GRANT CONNECT` only warns "no
privileges were granted" (staging, 2026-12-04): CONNECT already comes
from the privileges OpenTofu sets.
**Stop** if another one fails: the chart's `db-init` Job needs a change
first (plan §5.3).

## 11. Add-ons

Check `acme_email` in `infra/envs/$env/addons/terraform.tfvars`, then:

```sh
tofu -chdir=infra/envs/$env/addons init
tofu -chdir=infra/envs/$env/addons apply
```

**Check**:

```sh
kubectl get gatewayclass traefik                       # Accepted: True
kubectl -n traefik get svc traefik                     # EXTERNAL-IP = the reserved IPs
kubectl get clustersecretstore scaleway                # Ready: True
kubectl -n keycloak-operator rollout status deploy/keycloak-operator
kubectl get storageclass sfs-standard
```

If `tofu apply` fails on the Gateway API CRDs because they already exist
(installed by Kapsule's Cilium), note the version Kapsule ships and tell
the team: the `gateway_api` resources then have to go (plan §4.3).

## 12. Images

Pick the first release: follow steps 2–3 of the
[application upgrade runbook](upgrade-apps.md#2-pick-the-versions)
(there is no current version to compare with yet). Then set
`kikos_image_tag` and `mcp_image_tag` in
`infra/versions.yaml` to `$kikos_image_tag` and `$mcp_image_tag`, and commit.

**Check**: `docker manifest inspect` finds all the images on ghcr.io
(upgrade runbook, step 3).

## 13. Application settings

In `environments/$env/app.yaml`, set at least `KIK_LLM_MODEL` (and
`KIK_LLM_BASE_URL` if the model is not on Scaleway's Generative APIs) and
the administrator's address `KIK_ADMIN_EMAIL`. Commit.

**Check**: `git diff origin/main -- environments/$env` shows only the
values you meant to set.

## 14. Apps

```sh
tofu -chdir=infra/envs/$env/apps init
tofu -chdir=infra/envs/$env/apps apply
```

The first apply takes 10–20 minutes: Keycloak starts and the realm is
imported, then the app's setup Job migrates the database. It ends with the
rollout check and `helm test`.

**Check**:

```sh
kubectl -n potj get certificate          # all Ready (Let's Encrypt, HTTP-01)
curl -sI https://www.promptsonthejob.nl/  # 302, to the sign-in
curl -s  https://auth.promptsonthejob.nl/realms/potj/.well-known/openid-configuration | jq .issuer
```

If a certificate stays not ready, `kubectl -n potj describe challenge`
shows why; usually DNS that has not switched yet (step 6).

## 15. Keycloak administrators

The bootstrap admin is in Secret Manager (`potj-keycloak-bootstrap-admin`).
Sign in at `https://auth.promptsonthejob.nl/admin/` with it and, as plan
§6.2 describes:

1. create named administrators in the `master` realm, each with 2FA
   (OTP or WebAuthn), with the fine-grained permissions of §6.2;
2. create the break-glass account and store its credentials in the
   password manager;
3. delete the bootstrap admin **user** (keep the bootstrap service
   client: keycloak-config-cli uses it).

**Check**: you can sign in as a named administrator with 2FA, and the
bootstrap admin user is gone.

## 16. The first municipality

Follow the runbook
[Provision a new municipality](add-municipality.md). Until a
municipality is listed, nobody can sign in through OIDC: that is expected.

**Check**: a user of that municipality can sign in at
`https://www.promptsonthejob.nl/`.

## 17. Clean up

- Delete the organisation API key from step 3.
- Keep the cluster in your `~/.kube/config` only where you need it: it is in
  the platform state as well, and `potj kubeconfig` adds it again.

Set up staging with steps 8–14 too, with `env=staging` and the staging
credentials. It stays running on a single node
([infra/README.md](../../infra/README.md#staging)).

## Completion checklist

- [ ] Three passphrases in the password manager
- [ ] Bootstrap state in `potj-production-tfstate`, no local state files
- [ ] Both DNS zones active at Scaleway
- [ ] GitHub environments `production` and `staging` with their secrets
- [ ] Database spike passed (or the `db-init` change is planned)
- [ ] `https://www.promptsonthejob.nl/` and `auth.` serve valid certificates
- [ ] Named Keycloak administrators with 2FA; bootstrap admin user deleted
- [ ] First municipality can sign in
- [ ] Organisation API key deleted
