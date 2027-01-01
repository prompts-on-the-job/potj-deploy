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
| Both (a new application in the IdP) | Both | 2, with the secret from 1 written before the merge |

**Time it with the municipality.** An IdP usually lets the old and the
new secret both work for a while (Entra ID: two client secrets side by
side). Ask them to add the new one, change it here, check, and only then
remove the old one. A new client ID or issuer has no such overlap: agree
on a moment.

## 0. Cluster access

`potj` needs the credentials and the cluster of the environment: see
[step 8 of the setup runbook](setup.md#8-credentials-for-the-environment). It
finds the name of the secret in the municipality lists, so get the latest:

```sh
git -C municipalities switch main && git -C municipalities pull
```

**Check**: `potj doctor --env production` (or `staging`) shows no `FAIL`, and
`potj municipality verify <slug> --env production` no problems.

## 1. Rotate the client secret

The secret is not in git, so there is no pull request.

1. Get the new secret from the municipality's IdP administrator through
   the password manager or another encrypted channel.

2. Replace it. The command asks for the secret, so it does not get on the
   command line or in the shell history. Paste the bare secret, not JSON:

   ```sh
   potj idp rotate <slug> --env production
   ```

   This adds a version to the secret in Secret Manager, copies it into the
   cluster (External Secrets would otherwise do that within the hour), and
   runs the `potj-idm-config` Job of the last deploy again, which writes it
   into the realm. It changes nothing when a deploy is busy. If it stops
   halfway, it says how to go on.

   **Check**: the last lines say how to test the sign-in and how to disable
   the old version.

3. Go on with [3. Verify](#3-verify). After that, the municipality removes
   the old secret in its IdP. Disable the old version in Secret Manager:

   ```sh
   potj idp secret list <slug> --env production
   potj idp secret disable <slug> <old revision> --env production
   ```

## 2. Change settings in git

For the client ID, issuer, endpoints, `extraScopes` or e-mail domains.

1. On a branch of the private repository, checked out in `municipalities/`
   ([infra/README.md](../../infra/README.md#municipality-lists)), change the
   entry in `municipalities/<env>/municipalities.yaml`:

   ```sh
   git -C municipalities switch main && git -C municipalities pull
   git -C municipalities switch -c idp-<slug>
   ```

   The rules of [Provision a new municipality, step 4](add-municipality.md#4-change-the-configuration)
   apply: take the issuer and endpoints from `potj idp discover <issuer>`,
   quote `clientId`, keep `userInfoUrl`. For a scope the IdP needs on top of
   `openid email profile`, add it to `extraScopes`.

   Do not change the `slug`: it is the organization alias, the broker
   redirect URI and the schema name. A municipality that moves to another
   IdP keeps its slug.

   Changing `emailDomains` does not change existing accounts: they keep
   their address and their membership. See
   [Change a user's e-mail address](#change-a-users-e-mail-address).

   Check the lists with `potj municipality check`.

2. If the IdP gives a new client secret too, write it now: the deploy below
   reads the Kubernetes Secret.

   ```sh
   potj idp secret set <slug> --env production
   potj idp sync <slug> --env production
   ```

3. Commit, push and open a pull request there. Say in the description what
   changes on the municipality's side and when.

4. After review, merge. That starts a deploy, first to staging. For a change
   in `production/municipalities.yaml`, have the
   [Production](https://github.com/prompts-on-the-job/potj-deploy/actions/workflows/production.yaml)
   run that follows approved, at the moment agreed with the municipality.

   It updates the `potj-idm` release (and `potj`, which reads the same list).
   Its upgrade runs the `potj-idm-config` Job.

   **Check**: the run is green, and
   `potj logs idm-config --env production` shows no error.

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

## Change a user's e-mail address

Keycloak takes the e-mail address from the IdP only when it creates the
account. It ignores a later change, because it would not check the new
address against the municipality's `emailDomains`. First and last names do
follow the IdP on every sign-in.

When someone's address really changes (a new name, or the municipality moves
to another domain):

1. Have the municipality's IdP administrator confirm the old and the new
   address. The new one must be in the entry's `emailDomains`; add a new
   domain first, with section 2. **Keycloak does not check this** when an
   administrator edits an address.
2. In Keycloak, realm `potj`, **Users** → search the old address. Check under
   **Identity provider links** that the account belongs to `<slug>`.
3. Change **Email**, leave **Email verified** on, and save.

**Do not delete the account** to have the next sign-in create it again. The
new account has another `sub`, so the app makes a second, empty account
instead of using the existing one.

The old address stays the account's **username**, which Keycloak doesn't let
an administrator edit. That matters only when the municipality later gives
the old address to someone else: their first sign-in fails with
`User with username … already exists`. Then turn on **Realm settings → Login →
Edit username**, set the first account's username to its current address, and
turn the setting off again.

**Check**: the user signs in and lands in the municipality's hub, with the
same prompts as before.

## Find accounts with an address outside the domains

Until the chart set the sync mode to IMPORT, an IdP could change the address
of an existing account to any other. Such an address stays after the upgrade:
a sign-in no longer corrects it. Run this once after that upgrade, and after
removing a domain from an entry. It only reads: PostgreSQL refuses writes in
the session.

In the shell of `potj exec --env production`:

```sh
secret() { scw secret version access-by-path secret-name="$1" secret-path=/potj revision=latest_enabled region=nl-ams project-id="$project_id" -o json | jq -r .data | base64 -d; }
db=$(secret potj-keycloak-db)
host=$(tofu -chdir=infra/envs/$env/platform output -json postgres | jq -r .host)

kubectl run psql-check --rm -it --restart=Never --image=docker.io/library/postgres:17 \
  --env=PGHOST="$host" --env=PGDATABASE=keycloak --env=PGSSLMODE=require \
  --env=PGOPTIONS='-c default_transaction_read_only=on' \
  --env=PGUSER="$(jq -r .username <<<"$db")" \
  --env=PGPASSWORD="$(jq -r .password <<<"$db")" \
  -- psql -P pager=off -c "
    SELECT o.alias AS municipality, u.email, u.id AS account,
           m.user_id IS NOT NULL AS member
    FROM realm r
    JOIN org o ON o.realm_id = r.id
    JOIN user_entity u ON u.realm_id = r.id
    LEFT JOIN user_group_membership m
      ON m.user_id = u.id AND m.group_id = o.group_id
    WHERE r.name = 'potj'
      AND (m.user_id IS NOT NULL OR EXISTS (
        SELECT FROM federated_identity f
        WHERE f.user_id = u.id AND f.identity_provider = o.alias))
      AND NOT EXISTS (
        SELECT FROM org_domain d
        WHERE d.org_id = o.id
          AND lower(d.name) = lower(split_part(u.email, '@', 2)))
    ORDER BY 1, 2;"
```

The output has personal data: don't paste it in an issue or pull request.
For each account, ask the municipality what the address should be:

- `member` is `t`: the account works in the app, with an address that is not
  the municipality's. Correct it as in
  [Change a user's e-mail address](#change-a-users-e-mail-address). If the
  address belongs to another municipality, first find out how it got there.
- `member` is `f`: an account from before Keycloak refused such a first
  sign-in. It had this address (or none) from the start, and the app has
  always refused it. It also keeps the real owner of the address from signing
  in (`User with email … already exists`). Delete it; once the IdP sends the
  right address, the next sign-in creates it as a member.

**Check**: a second run gives no rows, or only accounts you decided to leave.

## If it fails

**The sign-in fails after the IdP with `invalid_client` or
`unauthorized_client`** (**Events → User events** in Keycloak, or the
`potj-idm` log): Keycloak still sends the old secret, or the new one is
wrong.

- Bring the cluster and the realm up to date again:

  ```sh
  potj idp sync <slug> --env production
  potj idp apply --env production
  ```

- If it still fails, compare the secret's first characters with the
  administrator, without sending it. In the shell of
  `potj exec --env production`:

  ```sh
  kubectl -n potj get secret idp-<slug> -o jsonpath='{.data.clientSecret}' \
    | base64 -d | cut -c1-4; echo
  ```

**The Job fails with a missing Secret**: see
[Provision a new municipality, If it fails](add-municipality.md#if-it-fails).

**To go back**: disable the new version with `potj idp secret disable`, so the
previous one is the latest enabled. Then run `potj idp sync` and
`potj idp apply` as above. For a setting, revert the pull request, which deploys
again.

## Completion checklist

- [ ] Change agreed and timed with the municipality's IdP administrator
- [ ] New secret in Secret Manager, nowhere else; or the setting merged
- [ ] ExternalSecret synced after the new version
- [ ] `potj-idm-config` Job ran after the change and succeeded
- [ ] Test user signed in through the municipality's IdP and saw the hub
- [ ] Old secret disabled in Secret Manager and removed in the IdP
