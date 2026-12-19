# Runbook: update a municipality's identity provider

| | |
| --- | --- |
| **When** | A municipality's IdP changes: a new client secret (rotation or expiry), a new client ID, other endpoints or issuer, or another scope |
| **Who** | Someone with the environment's CI key and state passphrase, working with the municipality's IdP administrator; for settings in git, a second person reviews the pull request |
| **Duration** | About 15 minutes for a secret, 30 for settings in git |
| **Impact** | Sign-ins of that municipality fail between the IdP's change and the realm's. Existing sessions stay. Other municipalities are not affected. |
| **Result** | Keycloak's identity provider `<slug>` uses the new settings, and the municipality's users sign in again |

Keycloak does not read the IdP settings at sign-in time from the
cluster. The `potj-idm-config` Job writes them into the realm (Keycloak's
database), and it runs only when the `potj-idm` release is installed or
upgraded. Each change below ends with that Job.

| What changes | Where it lives | Section |
| --- | --- | --- |
| Client secret | Secret Manager `idp-<slug>` → ExternalSecret → Kubernetes Secret | [1](#1-rotate-the-client-secret) |
| Client ID, issuer, endpoints, `extraScopes`, e-mail domains | `<env>/municipalities.yaml` in the private repository `municipalities` | [2](#2-change-settings-in-git) |
| Both (a new application in the IdP) | Both | 2, with the secret from 1 written before the apply |

**Time it with the municipality.** An IdP usually lets the old and the
new secret both work for a while (Entra ID: two client secrets side by
side). Ask them to add the new one, change it here, check, and only then
remove the old one. A new client ID or issuer has no such overlap: agree
on a moment.

## 0. Credentials

Start with the credentials block of the
[setup runbook, step 8](setup.md#8-credentials-for-the-environment) for
the environment (`env=staging` or `env=production`), and:

```sh
export KUBECONFIG=~/.kube/potj-$env
slug=simplon      # the municipality's slug
name=idp-$slug    # its idp.clientSecretRef.name in municipalities.yaml
```

Work from an up-to-date `main`, the code that is deployed:

```sh
git switch main && git pull
```

**Check**: `kubectl -n potj get externalsecret "$name"` shows it
`Ready`, and `helm -n potj status potj-idm` shows `deployed`.

## 1. Rotate the client secret

The secret is not in git, so there is no pull request.

1. Get the new secret from the municipality's IdP administrator through
   the password manager or another encrypted channel.

2. Add it as a new version in Secret Manager, without putting it on the
   command line or in the shell history:

   ```sh
   id=$(scw secret secret list region=nl-ams project-id=$project_id name=$name -o json | jq -r '.[0].id')
   f=$(mktemp); read -rs -p 'Client secret: ' s; printf '%s' "$s" > "$f"; unset s; echo
   scw secret version create "$id" data=@"$f" region=nl-ams >/dev/null; rm -f "$f"
   ```

   The value is the bare secret, not JSON. External Secrets reads the
   latest enabled version.

   **Check**: the new revision is listed as `enabled`:

   ```sh
   scw secret version list "$id" region=nl-ams -o json | jq -r '.[] | "\(.revision) \(.status)"'
   ```

3. Copy it into the cluster now. The ExternalSecret otherwise picks it up
   only at its next hourly refresh:

   ```sh
   kubectl -n potj annotate externalsecret "$name" force-sync=$(date +%s) --overwrite
   kubectl -n potj get externalsecret "$name" -o jsonpath='{.status.refreshTime}{" "}{.status.conditions[0].reason}{"\n"}'
   ```

   **Check**: the refresh time is a few seconds ago and the reason is
   `SecretSynced`.

4. Write it into the realm. Neither the chart nor its values changed, so
   an `apps` apply does nothing; upgrade the release with the values it
   already has, which runs the `potj-idm-config` Job again:

   ```sh
   helm upgrade potj-idm charts/potj-idm -n potj --reuse-values --wait --timeout 10m
   kubectl -n potj logs job/potj-idm-config
   ```

   **Stop** if `helm upgrade` would change anything besides re-running
   the Job, that is, if your checkout is not the deployed code. With the
   helm-diff plugin, `helm diff upgrade potj-idm charts/potj-idm -n potj
   --reuse-values` should show no change.

   **Check**: the Job succeeded
   (`kubectl -n potj get job potj-idm-config`: `1/1`). `IMPORT_CACHE_ENABLED`
   is off in the chart, so the Job always imports the realm. A run
   that takes only one or two seconds and changes nothing means an older
   chart; see [If it fails](#if-it-fails).

5. Go on with [3. Verify](#3-verify). After that, the municipality removes
   the old secret in its IdP. Disable the old version in Secret Manager:

   ```sh
   scw secret version disable "$id" revision=<old revision> region=nl-ams
   ```

## 2. Change settings in git

For the client ID, issuer, endpoints, `extraScopes` or e-mail domains.

1. On a branch of the private repository, checked out in `municipalities/`
   ([infra/README.md](../../infra/README.md#municipality-lists)), change the
   entry in `municipalities/$env/municipalities.yaml`:

   ```sh
   git -C municipalities switch main && git -C municipalities pull
   git -C municipalities switch -c idp-$slug
   ```

   The rules of [Provision a new municipality, step 4](add-municipality.md#4-change-the-configuration)
   apply: take the issuer and endpoints from the IdP's discovery
   document, quote `clientId`, keep `userInfoUrl`. For a scope the IdP
   needs on top of `openid email profile`, add it to `extraScopes`.

   Do not change the `slug`: it is the organization alias, the broker
   redirect URI and the schema name. A municipality that moves to another
   IdP keeps its slug.

2. If the IdP gives a new client secret too, write it now, as in section
   1, steps 1 and 2: the apply below reads the Kubernetes Secret.

3. Commit, push and open a pull request there. Say in the description what
   changes on the municipality's side and when.

4. After review, merge and apply from an up-to-date `main` of both
   repositories:

   ```sh
   git switch main && git pull
   git -C municipalities switch main && git -C municipalities pull
   tofu -chdir=infra/envs/$env/apps apply
   ```

   The plan updates the `potj-idm` release (and `potj`, which reads the
   same list). Its upgrade runs the `potj-idm-config` Job. If a new
   secret was written in step 2, force the ExternalSecret first (section
   1, step 3), or the Job may still see the old value.

   **Check**: the apply ends with `Apply complete!`, and
   `kubectl -n potj logs job/potj-idm-config` shows no error.

## 3. Verify

In Keycloak (`https://auth.<domain>/admin/`, realm `potj`),
**Identity providers → `<slug>`**: enabled, with the issuer, client ID
and (under **Advanced**) the scopes you expect. The client secret is
shown masked; the sign-in below is what tests it.

Then with a test user of the municipality:

1. Open `https://www.<domain>/` in a private window and enter an address
   in the municipality's domain. You are sent to the municipality's IdP.
2. After signing in there, you land in the municipality's hub.

**Check**: both work. Tell the municipality's IdP administrator it is
done, so they can remove the old secret or application.

## If it fails

**The sign-in fails after the IdP with `invalid_client` or
`unauthorized_client`** (**Events → User events** in Keycloak, or the
`potj-idm` log): Keycloak still sends the old secret, or the new one is
wrong.

- `kubectl -n potj get externalsecret "$name"`: if the refresh time is
  before your new version, force it again (section 1, step 3).
- Run section 1, step 4 again.
- If it still fails, compare the secret's first characters with the
  administrator, without sending it:

  ```sh
  kubectl -n potj get secret "$name" -o jsonpath='{.data.clientSecret}' \
    | base64 -d | cut -c1-4; echo
  ```

**The Job ran but the IdP did not change**: the chart in your checkout
has the realm import cache on (from before `IMPORT_CACHE_ENABLED=false`).
keycloak-config-cli then skips the import, because the realm file holds
`$(env:…)` placeholders and its checksum does not change with the secret.
Upgrade from a checkout with the fix, or run the Job once with the cache
off.

**The Job fails with a missing Secret**: see
[Provision a new municipality, If it fails](add-municipality.md#if-it-fails).

**To go back**: in Secret Manager, disable the new version so the
previous one is the latest enabled, then section 1, steps 3 and 4. For a
setting, revert the pull request and apply `apps`.

## Completion checklist

- [ ] Change agreed and timed with the municipality's IdP administrator
- [ ] New secret in Secret Manager, nowhere else; or the setting merged
- [ ] ExternalSecret synced after the new version
- [ ] `potj-idm-config` Job ran after the change and succeeded
- [ ] Test user signed in through the municipality's IdP and saw the hub
- [ ] Old secret disabled in Secret Manager and removed in the IdP
