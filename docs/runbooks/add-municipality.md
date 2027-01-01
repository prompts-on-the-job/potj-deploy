# Runbook: provision a new municipality

| | |
| --- | --- |
| **When** | A municipality signs up and its users should sign in with their own identity provider (IdP) |
| **Who** | Someone with the environment's CI key and state passphrase, working with the municipality's IdP administrator; a second person reviews the pull request |
| **Duration** | About an hour of work, plus the time the municipality needs to register the application in its IdP |
| **Impact** | None for existing municipalities. The Keycloak realm and the app are reconfigured in place. |
| **Result** | A hub (`org_<slug>` schema) in the app and a Keycloak organization that sends the municipality's e-mail domains to its own IdP |

A municipality is one entry in `<env>/municipalities.yaml` in the private
repository
[municipalities](https://github.com/prompts-on-the-job/municipalities).
The same file drives both sides:

- **Keycloak** (`potj-idm` release): the realm config Job creates an
  organization per entry, with its e-mail domains and an OIDC identity
  provider. Users who enter an address in one of those domains are sent to
  that IdP; their tokens carry `organization: <slug>`.
- **App** (`potj` release): the setup Job (`potj_hubs_sync`) creates the
  hub and its schema `org_<slug>`, grants `potj_app` and `potj_mcp`
  access to it, and gives a hub without an administrator the entry's
  `administrators`.

The IdP client secret never goes into git. It lives in Secret Manager as
`idp-<slug>`, and External Secrets copies it into the cluster for the
realm config Job.

This runbook covers OpenID Connect, for example Microsoft Entra ID. The
chart also accepts `type: saml`, but no SAML IdP has been tested yet. First
and last names are not taken from one, and its e-mail addresses are **not
fully checked** against `emailDomains`: add that check to the chart before
connecting one.

## 1. Agree on the slug

The slug identifies the municipality everywhere: hub slug, Keycloak
organization alias, `organization` claim and schema name (`org_` + slug,
`-` → `_`). It **can't be changed later** without moving data.

- lower case letters, digits and `-`, for example `den-haag`;
- usually the municipality's name without "Gemeente".

**Check**: the slug is not in `production/municipalities.yaml`
yet, and the team agrees on it.

## 2. Exchange details with the municipality

Send the municipality's IdP administrator what to register: a confidential web
application (in Entra ID: *App registrations → New registration*, platform
*Web*). This prints the settings, with the redirect URIs for the slug:

```sh
potj municipality request <slug> --env production
```

In Entra ID, `email` in the ID token is an optional claim.

Ask back:

- **all** e-mail domains its users have, for example `denhaag.nl`. A user
  can sign in for the first time only when the address its IdP sends is in
  one of these domains. With another address, or none, Keycloak refuses the
  sign-in and stores nothing. Ask whether every account in its IdP has such
  an address; a subdomain counts as another domain. Keycloak keeps the address
  of the first sign-in: later changes in the IdP are
  [made by hand](update-idp.md#change-a-users-e-mail-address);
- the e-mail addresses of the hub's **first administrators**: they manage
  its members and roles in the app's Admin. Each must be the address the
  IdP sends in the `email` claim (not an alias), in one of the domains
  above, because the app recognises them by it at their first sign-in;
- the **issuer** URL (in Entra ID:
  `https://login.microsoftonline.com/<tenant ID>/v2.0`);
- the **client ID**;
- the **client secret**, through the password manager or another
  encrypted channel, never by e-mail or chat.

The endpoint URLs come from the IdP's discovery document. This shows them, and
fails when the IdP calls itself something else than the issuer you were given:

```sh
potj idp discover https://login.microsoftonline.com/<tenant ID>/v2.0
```

**Check**: you have the domains, administrators, issuer, client ID and the
secret, and `potj idp discover` shows the endpoints.

## 3. Cluster access

`potj` needs the credentials and the cluster of the environment you change:
see [step 8 of the setup runbook](setup.md#8-credentials-for-the-environment).

**Check**: `potj doctor --env production` (or `staging`) shows no `FAIL`.

## 4. Change the configuration

The lists are in the private repository, checked out in `municipalities/`
([infra/README.md](../../infra/README.md#municipality-lists)). On a branch
there:

```sh
git -C municipalities switch main && git -C municipalities pull
git -C municipalities switch -c municipality-<slug>
```

1. Add the entry. Repeat `--domain` and `--admin` for more than one:

   ```sh
   potj municipality add den-haag --env production \
     --name "Gemeente Den Haag" --domain denhaag.nl --admin <address> \
     --issuer https://login.microsoftonline.com/<tenant ID>/v2.0 \
     --client-id "<client ID>"
   ```

   It reads the endpoints from the IdP, adds the entry to
   `municipalities/<env>/municipalities.yaml`, and checks both lists. The
   entry looks like this:

   ```yaml
   municipalities:
     # … existing entries …
     - slug: den-haag
       name: Gemeente Den Haag
       active: true
       emailDomains: [denhaag.nl]
       administrators: [<address>]   # the hub's first administrators
       idp:
         type: oidc
         issuer: https://login.microsoftonline.com/<tenant ID>/v2.0
         clientId: "<client ID>"   # always quoted: a numeric ID would be rounded
         clientSecretRef: {name: idp-den-haag, key: clientSecret}
         # extraScopes: [<scope>]  # only if the IdP needs more than openid email profile
         config:
           authorizationUrl: <authorization_endpoint>
           tokenUrl: <token_endpoint>
           jwksUrl: <jwks_uri>
           userInfoUrl: <userinfo_endpoint>
           logoutUrl: <end_session_endpoint>
   ```

   When you change it by hand, take `issuer` and the endpoints from
   `potj idp discover`, not from documentation: `issuer` must equal the
   `iss` in the IdP's tokens, and `logoutUrl` is the `end_session_endpoint`,
   not the token revocation endpoint. Quote `clientId`: some IdPs (Zitadel,
   for one) use long numeric IDs, which YAML would read as a number and
   round. The chart refuses an unquoted one. Give `userInfoUrl` too: some
   IdPs (Zitadel, for one) put e-mail and names only in the userinfo
   response, and without an e-mail address Keycloak refuses the first
   sign-in. Keycloak asks the IdP for `openid email profile`. When the IdP
   administrator says the application needs another scope (for one that
   releases groups or roles, say), add it with `--extra-scope` and the exact
   name they give; it is asked for on top of the three, never instead.

   `administrators` needs a prompts-on-the-job release newer than 0.12.1
   (`kikos_image_tag` in `infra/versions.yaml`); an older
   one ignores it without a message. The addresses get the admin role only
   while the hub has no administrator: see
   [Administrators](#administrators). Each must be in one of the entry's
   `emailDomains`: CI refuses any other, and the setup Job skips it.

   OpenTofu creates the secret named in `clientSecretRef.name`; use
   `idp-<slug>`.

2. Look at the change, and check the lists again if you edited them:

   ```sh
   git -C municipalities diff
   potj municipality check
   ```

**Check**: it accepts both lists.

Commit and push in `municipalities/`, and open a pull request there. The
client secret is not in it. Have a second person review it: GitHub doesn't
enforce that in that repository.

## 5. Create the secret

Merge the pull request. That starts a deploy: first to staging, and then a
[Production](https://github.com/prompts-on-the-job/potj-deploy/actions/workflows/production.yaml)
run that waits for approval. Have it approved for an entry in
`production/municipalities.yaml`.

The deploy creates the secret `idp-<slug>` in Secret Manager, without a value.
It then stops at *Check the IdP client secrets*, before it touches the
applications. That is expected: a person has to write the value.

**Check**: the run failed at that step, not at an earlier one.

Write the client secret into it. The command asks for it, so it does not get
on the command line or in the shell history:

```sh
potj idp secret set <slug> --env production
```

(Or in the console: **Secret Manager → `idp-<slug>` → Add version**.)
The value is the bare secret, not JSON.

**Check**: `potj idp secret list <slug> --env production` shows one enabled
version.

## 6. Finish the deploy

In the run that stopped: *Re-run failed jobs*. A production run has to be
approved again.

The plan creates the `idp-<slug>` ExternalSecret and updates the
`potj-idm` and `potj` releases. During the apply:

1. External Secrets creates the Kubernetes Secret `idp-<slug>`;
2. the `potj-idm-config` Job adds the organization and its IdP to the
   realm;
3. the `potj-setup` Job creates the hub and schema `org_<slug>`, and the
   accounts of its administrators.

To watch the two Jobs:

```sh
potj logs idm-config --follow --env production
potj logs setup --follow --env production
```

**Check**: the run is green.

## 7. Verify

In the cluster:

```sh
potj municipality verify <slug> --env production
```

It checks the client secret and both Jobs, and shows what the setup Job says
about the municipality.

In Keycloak (`https://auth.<domain>/admin/`, realm `potj`):

- **Organizations → `<slug>`**: enabled, the e-mail domains verified,
  identity provider `<slug>` linked;
- **Identity providers → `<slug>`**: enabled, with the issuer and client
  ID from step 2.

Then with a test user of the municipality:

1. Open `https://www.<domain>/`, enter an address in the municipality's
   domain. You should be sent to the municipality's IdP, not to a
   password form.
2. After signing in there, you land in the municipality's hub.
3. Connect an MCP client to `https://mcp.<domain>/mcp` with the same
   user, and list the prompts: only this municipality's prompts.

**Check**: all three work, and the log of the `potj-setup` Job has no
warning about the administrators. Tell the municipality it is live, and
that its administrators can sign in (they get no e-mail from the app).
Record the date and slug in the team's onboarding log.

## If it fails

**The `potj-idm-config` Job fails with a missing Secret** (`secret
"idp-<slug>" not found`, or its pod stays in `CreateContainerConfigError`):
the Secret Manager secret has no version yet, so External Secrets could not
create the Kubernetes Secret. Do step 5, copy the secret into the cluster with
`potj idp sync <slug> --env <env>`, then re-run the failed jobs.

**The Job fails on the realm import**: its log names the setting. Usually
an endpoint URL or the issuer; fix the entry in a new pull request and
apply `apps` again.

**Sign-in shows a Keycloak error after the IdP**: check the
municipality's side first: the redirect URI must match exactly, and the
ID token or the userinfo response must carry `email`. **Events → User
events** in the Keycloak admin console show the broker error.

**After the IdP, the user reads that their e-mail address is not in one of
the organisation's domains, or was not sent**: Keycloak refused the first
sign-in. It stored no account, so there is nothing to delete. **User events**
has only an `IDENTITY_PROVIDER_FIRST_LOGIN` for it, with the address and
without an error. Fix the cause, and the user signs in again:

- an address outside `emailDomains`: if the domain is the municipality's, add
  it to the entry; if not, the municipality gives the user an address in its
  own domain;
- no address: the account has none in the IdP, or the IdP sends it only
  through userinfo; then add `userInfoUrl` to the entry.

**After the IdP, Keycloak says the user already exists**: another account has
this e-mail address, or still has it as its username. See
[Find accounts with an address outside the domains](update-idp.md#find-accounts-with-an-address-outside-the-domains)
and [Change a user's e-mail address](update-idp.md#change-a-users-e-mail-address).

**The IdP sign-in works, but the app answers "Authentication failed"**
(`403` on `/oidc/callback` in the `potj-web` log): the token has no
`organization` claim, because the account is not a member of the
municipality's organization. Such an account dates from before Keycloak
refused wrong addresses at the first sign-in. Fix the cause as above, then
delete the account in Keycloak (**Users** → the account): the next sign-in
creates it again, as a member. Do this only for an account the app has
always refused. One that has worked before gets a new `sub` that way, and
with it a second, empty account in the app: correct its address instead, see
[Change a user's e-mail address](update-idp.md#change-a-users-e-mail-address).

**Sign-in works but the app says the organisation is not available**: the
hub is missing or inactive. Check the `potj-setup` log and that the
entry has `active: true`.

**An administrator signs in but has no admin role, or is refused**: look
for a warning with their address in the `potj-setup` log, and see
[Administrators](#administrators). Without a warning, compare the address
in Keycloak (**Users** → the account) with the one in the entry: it must be
the same. Keycloak keeps the address of the first sign-in, also when the IdP
now sends another.

To back out, deactivate the municipality as below rather than removing
its entry: that is the path the Jobs are built for.

## Administrators

The setup Job runs on every deploy. It gives the listed `administrators` the
admin role when it creates the hub, or when the hub has no administrator. A
hub that has one is left alone: from then on the municipality manages its
administrators itself, in the app's **Admin → Members**.

- **To add or remove one later**: an administrator of the hub does it in
  Admin. Changing `administrators` has no effect on the roles.
- **If the hub has no administrator left**: every listed address gets the
  role at the next deploy, also one that had it before. Check the list, then
  apply `apps`.

Warnings about administrators are in the setup Job's log:

```sh
potj logs setup --municipality <slug> --env production
```

- **Listed as administrator, but is not one**: the hub has other
  administrators, and this address lost the role or was listed later.
  Nothing was changed. If that is right, remove the address from
  `administrators` to stop the warning; if not, an administrator gives the
  role in Admin.
- **Not in one of its e-mail domains**: the address is skipped. Correct the
  address, or add its domain to `emailDomains` if it is the municipality's.
- **Not made administrator**: the Job could not safely give the role, for
  example because several accounts have the address, the account is
  inactive or has a password (the sign-in through the IdP can't be linked
  to it then), the account signs in to another municipality, or it is the
  platform's own `KIK_ADMIN_EMAIL`. The warning
  says which. If the hub got another administrator, that one adds the
  person in Admin; otherwise fix the cause, and the next deploy tries again.

## Deactivating a municipality

Set `active: false` on its entry and merge that, which starts a deploy. The
organization and IdP are disabled, so nobody of that municipality can sign
in, and the hub is deactivated. No data is deleted: the schema `org_<slug>`
and its uploads stay. Keep the entry in the list with `active: false`;
deleting the data is a separate decision, outside this runbook.

## Completion checklist

- [ ] Slug agreed
- [ ] Application registered in the municipality's IdP with the redirect URI
- [ ] Entry reviewed and merged in the private repository
- [ ] Client secret in Secret Manager, nowhere else
- [ ] Deploy run green
- [ ] Organization and IdP enabled in Keycloak
- [ ] No warnings about administrators in the `potj-setup` log
- [ ] Test user signed in through the municipality's IdP and saw the hub
- [ ] MCP shows only this municipality's prompts
- [ ] Municipality told; onboarding logged
