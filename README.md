# potj-deploy

Deployment of **Prompts on the Job** (Kik-OS + Prompts, its MCP server
gomcp, and Keycloak as the identity provider) on a Haven-compliant
Kubernetes cluster: locally on the
[haven-container](https://github.com/prompts-on-the-job/k3d-haven) k3d
cluster, and in production on a managed Haven cluster.

The design is in [docs/plan.md](docs/plan.md); the contracts with the other
repositories are in [docs/interfaces.md](docs/interfaces.md).
Operating it on Scaleway: [docs/runbooks](docs/runbooks/README.md).

| Host | Serves |
| --- | --- |
| `www.<domain>` | Kik-OS / Prompts (daphne), `/assets/` from the assets image |
| `mcp.<domain>` | gomcp: `/mcp` (Streamable HTTP), `/.well-known/oauth-protected-resource` |
| `auth.<domain>` | Keycloak, realm `potj` (one organization per municipality) |

## Layout

```text
charts/
  potj-gateway/         Gateway API Gateway: HTTPS listeners www/mcp/auth,
                        HTTP listener that only redirects (cert-manager TLS)
  potj-idm/             Keycloak CR, its CNPG database, auth.<domain> route,
                        realm potj as code (keycloak-config-cli hook Job)
  prompts-on-the-job/   web, assets, mcp, embeddings (prompt search), Valkey,
                        CNPG Cluster or external PostgreSQL, db-init + setup
                        hook Jobs, NetworkPolicies, helm tests
platform/
  cnpg/                 CloudNativePG operator (pinned chart) + install.sh
  keycloak-operator/    Keycloak operator manifests (vendored, pinned) +
                        install.sh
environments/
  local/                values for the k3d cluster + two test municipalities
  production/           *.example.yaml for a managed cluster
cmd/potj/, internal/    potj: the command line tool of the runbooks
scripts/
  dev-up.sh             deploy everything on the local cluster, with the
                        published images pulled and imported into k3d
  trust-ca.sh           trust the cluster CA on this machine
  e2e.sh                end-to-end checks (OIDC, MCP, gateway)
  access-sql            break-glass psql session on the managed database
  lint.sh               the CI lint checks
```

Three releases per installation, in one namespace, installed in this order:

1. `potj-gateway`: the Gateway the other two attach their routes to.
2. `potj-idm`: Keycloak must be up before the app (gomcp fetches the JWKS at
   start, kik-oidc the discovery document on the first sign-in).
3. `potj`: the application (`charts/prompts-on-the-job`).

The operators are cluster-scoped and installed once per cluster from
`platform/`.

## Pinned versions

| Component | Version | Where |
| --- | --- | --- |
| CloudNativePG operator | 1.30.2 (chart `cloudnative-pg` 0.29.2) | `platform/cnpg/install.sh` |
| PostgreSQL (app) | `ghcr.io/cloudnative-pg/postgresql:18.7-standard-trixie` (includes pgvector) | app `values.yaml` |
| PostgreSQL (Keycloak) | `ghcr.io/cloudnative-pg/postgresql:18.7-minimal-trixie` | idm `values.yaml` |
| Keycloak + operator | 26.8.3 (keycloak-k8s-resources tag `26.8.3`, cluster-wide) | `platform/keycloak-operator/VERSION` |
| keycloak-config-cli | `6.6.0-26.8.1` | idm `values.yaml` |
| Valkey | `valkey/valkey:9.2.1-alpine3.24` | app `values.yaml` |
| Helper image | `alpine:3.24.4` (CA bundle, helm test) | app `values.yaml` |
| Gateway API | `gateway.networking.k8s.io/v1`, standard channel | from the cluster |

keycloak-config-cli 6.6.0 imports Keycloak Organizations, including
identity provider links, domains and members (organizations were silently
ignored on Keycloak 26.4+ before 6.6.0). The Job runs it with
`IMPORT_MANAGED_ORGANIZATION=no-delete`: the default (`full`) would remove
organization members that are not in the file, i.e. every user who joined
through their municipality's IdP.

## Local quickstart

Requirements: the haven-container cluster
(`../haven-container/scripts/cluster-up.sh`), `kubectl`, `helm`, `k3d`,
`jq`, Docker with buildx (or Colima), and sibling checkouts of
prompts-on-the-job, gomcp, kik-os, kik-prompts, kik-oidc and patterns.

```sh
scripts/dev-up.sh          # operators, namespace potj, CA, images, 3 releases
scripts/trust-ca.sh        # once per cluster: trust haven-ca on the host
helm test potj -n potj
scripts/e2e.sh
```

`SKIP_BUILD=1` reuses the images already in the cluster; `SKIP_OPERATORS=1`
skips the operator installs. `LLM_API_KEY`, `LLM_BASE_URL` and `LLM_MODEL`
configure the assistant.

| URL | |
| --- | --- |
| <https://www.potj.localhost:8443/> | Prompts on the Job (signs in through Keycloak) |
| <https://mcp.potj.localhost:8443/mcp> | MCP server |
| <https://auth.potj.localhost:8443/admin/> | Keycloak admin console |

Local test users (realm `potj`, password `test`): `alice@leiden.test`
(organization `leiden`) and `bob@utrecht.test` (`utrecht`). The public
client `potj-mcp-test` allows the password grant for automated checks:

```sh
curl --cacert <(kubectl -n potj get secret haven-ca -o jsonpath='{.data.ca\.crt}' | base64 -d) \
  https://auth.potj.localhost:8443/realms/potj/protocol/openid-connect/token \
  -d grant_type=password -d client_id=potj-mcp-test \
  -d username=alice@leiden.test -d password=test
```

The bootstrap Keycloak admin's password:

```sh
kubectl -n potj get secret potj-idm-bootstrap-admin \
  -o jsonpath='{.data.password}' | base64 -d
```

Inside the cluster, `*.potj.localhost` resolves to Traefik (CoreDNS rewrite
in haven-container), so pods use the same issuer URL as the browser. Pods
trust the cluster CA through `extraCA` (Secret `haven-ca`, copied from
`haven/haven-ca-root` by `dev-up.sh`). curl ignores DNS for `*.localhost`;
in a pod use `--connect-to ::traefik-cluster.haven.svc.cluster.local:`.

## How the app release starts

- The **db-init** Job (hook `post-install,pre-upgrade`, weight -10) waits
  for the database and the roles, creates `vector` in `public`, and sets the
  grants and default privileges for `potj_app` (DML) and `potj_mcp`
  (SELECT) on `public` and every `org_*` schema. It uses the CNPG superuser
  (CNPG mode) or the admin role (external mode).
- The **setup** Job (weight 0) runs `k8s-setup` as `potj_admin`: migrate,
  `potj_hubs_sync` with the municipality list (and `USAGE` grants on the hub
  schemas), `kik_setup`. The list is a hook ConfigMap, so a `pre-upgrade`
  run sees the new list.
- Web and MCP pods have a `wait-migrations` init container (as `potj_app`
  resp. `potj_mcp`, on the database they use).

**Do not use `--wait` (or `--atomic`) on the first install of the app
release.** Helm waits for Deployments *before* it runs post-install hooks,
while the pods wait for the post-install setup Job, so `--wait` deadlocks
until the timeout. Install without `--wait` (Helm still waits for the hook
Jobs) and check the rollouts afterwards, as `dev-up.sh` does. Upgrades may
use `--wait`: their setup Job is a pre-upgrade hook.

Set `--timeout` to cover the slowest migration.

## Production

Start from `environments/production/*.example.yaml`.

- **Database**: `postgresql.mode: external` for both releases. The app needs
  Secrets (keys `username`, `password`) for the three roles, a provider CA
  (`external.caSecret`, key `ca.crt`) for `sslmode=verify-full`, and
  `external.replicaHost` for MCP (or `mcp.database.target: primary`). The
  admin role must be able to `CREATE EXTENSION vector`. The MCP password
  must be URL-safe (it goes into gomcp's DSN).
- **Secrets**: use `existingSecret` everywhere (External Secrets, Sealed
  Secrets, the provider's vault). `KIK_OS_SECRET_KEY` must be set
  explicitly; the schema refuses an installation without it unless
  `secrets.existingSecret` is set. Losing it makes stored OIDC credentials
  unreadable.
- **Gateway**: either install `potj-gateway` with the platform's
  GatewayClass and an ACME issuer, or attach to a platform Gateway with
  `httpRoutes.{www,mcp}.parentRefs` (app) and `gateway.parentRefs` (idm);
  that Gateway must allow routes from our namespace and hold our
  certificates.
- **NetworkPolicies**: set `networkPolicy.gatewayPeers` to where the
  Gateway's data plane runs and `networkPolicy.egress.database` to the
  database subnet.
- **Images**: public images on ghcr.io, no pull secret needed; one
  immutable `image.tag` for server and assets, and the gomcp tag tested
  with it in `mcp.image.tag`.
- **MCP replicas**: gomcp keeps Streamable HTTP sessions in memory, so
  `mcp.replicas` stays 1 (and its HPA off) until gomcp has session affinity
  or a stateless mode.
- **Keycloak**: replace the bootstrap admin with named admins (2FA), give
  keycloak-config-cli a permanent service account
  (`keycloak.bootstrapAdmin.serviceExistingSecret`) before deleting the
  bootstrap one.

## Onboarding a municipality

One pull request changes `<env>/municipalities.yaml` in the private repository
[municipalities](https://github.com/prompts-on-the-job/municipalities)
(plus the IdP client Secret, created out of git). On Scaleway, follow the runbook
[Provision a new municipality](docs/runbooks/add-municipality.md).

```yaml
municipalities:
  - slug: leiden            # [a-z0-9-]; hub slug, organization alias, schema org_leiden
    name: Gemeente Leiden
    active: true            # false: hub deactivated, organization disabled
    emailDomains: [leiden.nl]
    administrators: [beheerder@leiden.nl] # optional: the hub's first administrators
    idp:
      type: oidc
      issuer: https://login.example/...
      clientId: abc
      clientSecretRef: {name: idp-leiden, key: clientSecret}
      extraScopes: [groups] # optional: scopes on top of openid email profile
      config:               # Keycloak IdP settings, e.g. the OIDC endpoints
        authorizationUrl: https://login.example/.../authorize
        tokenUrl: https://login.example/.../token
        jwksUrl: https://login.example/.../keys
```

Then upgrade both releases, hubs first:

```sh
helm upgrade potj charts/prompts-on-the-job -n potj \
  -f environments/<env>/app.yaml -f municipalities/<env>/municipalities.yaml
helm upgrade potj-idm charts/potj-idm -n potj \
  -f environments/<env>/idm.yaml -f municipalities/<env>/municipalities.yaml
```

The app's pre-upgrade setup Job creates and migrates the hub; the idm's
post-upgrade Job creates the organization, the identity provider and the
domain routing. Until the hub exists kik-oidc refuses the sign-in cleanly.
Removing an entry deactivates the hub (no schema is dropped); set
`active: false` to disable the organization as well.

## Upgrades

1. Bump the image tags (server/assets and gomcp together) in the
   environment's `app.yaml`, or the chart.
2. `helm upgrade potj ... --wait --timeout 30m`: db-init and setup run
   before any new pod; a failed migration aborts the upgrade and the old
   pods keep serving. Migrations must be backwards compatible for one
   release.
3. Keycloak: bump `platform/keycloak-operator/VERSION`, run
   `install.sh --update-manifests`, review the diff, then `install.sh`; bump
   the keycloak-config-cli tag to the matching build and upgrade
   `potj-idm`.
4. CloudNativePG: bump `CHART_VERSION` in `platform/cnpg/install.sh`; the
   PostgreSQL minor image is a value of each chart.

## Checks

`scripts/lint.sh` runs what CI runs (`.github/workflows/lint.yaml`):
`helm lint --strict` and `helm template` for the local and production
values, the schema rejections, kubeconform with CRD schemas (Keycloak from
the vendored CRDs, CNPG and Gateway API from the datreeio CRDs-catalog) and
shellcheck. For `potj`, CI runs `golangci-lint run` and `go test ./...`.
`.github/workflows/e2e.yaml` builds the cluster and runs
`dev-up.sh`, `helm test` and `e2e.sh`; it needs a `POTJ_CHECKOUT_TOKEN`
secret with read access to the private sibling repositories. Actions are
pinned in `.github/workflows/actions.lock` (`gh actions-lock`).
