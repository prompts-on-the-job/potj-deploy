# Plan: deploying Prompts on the Job on Haven

**Status:** draft, revised after fourth review (2026-12-02)

## 1. Goal and scope

Deploy one Prompts on the Job installation on a Haven-compliant Kubernetes
cluster:

| Host | Serves |
| --- | --- |
| `www.<domain>` | Kik-OS / Prompts (Django, daphne: HTTP + WebSockets), `/assets/` from the nginx assets image, `/media/` uploads |
| `mcp.<domain>` | gomcp: `/mcp` (Streamable HTTP) and `/.well-known/oauth-protected-resource` |
| `auth.<domain>` | Keycloak: the IdM for both services (ADR-001) |

Two targets, one chart:

| | Local / test | Production |
| --- | --- | --- |
| Cluster | `haven-container` (k3d, 3+3 nodes) | Managed Haven cluster |
| PostgreSQL | Self-managed, CloudNativePG operator | Managed PostgreSQL (or CNPG if the provider has none) |
| Valkey | Own instance (always) | Own instance (always) |
| IdM | Keycloak (operator) on `auth.potj.localhost` | Keycloak (operator) on `auth.<domain>`, run by us |
| Gateway | Traefik's Gateway API implementation | The platform's GatewayClass |
| TLS | `haven-ca` ClusterIssuer | Let's Encrypt / provider issuer |
| Images | Local k3d registry | ghcr.io (private, pull secret) |

Out of scope: building the platform itself (haven-container covers local),
monitoring dashboards. Onboarding municipalities is in scope, as code
(§6.4).

## 2. Current state (what the plan builds on)

- **prompts-on-the-job** builds two images from `container/Containerfile`:
  `server` (daphne, entrypoint `setup` | `web` | django-admin) and `assets`
  (nginx with collected static files). `compose.yaml` runs a `setup` one-shot
  before `server`; config is all `KIK_*` env vars (see `.env.example`).
  `KIK_TENANCY=schemas`: one Postgres schema per hub (municipality).
  `/srv/data` holds uploads (`media/`) and the built stylesheet.
- **kik-oidc** needs `OIDC_ISSUER`, `OIDC_CLIENT_ID/SECRET`, a stable
  `KIK_OS_SECRET_KEY`, and an `organization` claim in UserInfo that selects the
  hub by slug. Redirect URIs: `/oidc/callback`, `/oidc/logged-out`.
- **gomcp** reads `DSN` (`postgresql://`), `ISSUER`, `AUDIENCE`
  (default `prompt-gallery-api`), `URL`, `TRANSPORT=sse`, `PORT=8000`. It
  validates JWTs against the issuer's JWKS and fails at start if the issuer is
  unreachable. It has **no Containerfile** yet.
- **haven-container** provides Traefik (default IngressClass; its Gateway
  API provider is not enabled yet), cert-manager with `haven-ca`, SeaweedFS
  RWX storage (default StorageClass), Loki, metrics-server. Traefik is
  reachable on `127.0.0.1:8080/8443`.
- ADR-001: one Keycloak, a realm per municipality. ADR-002: MCP is a separate
  service with read-only access to the Kik-OS database.

## 3. New repository: `prompts-on-the-job/potj-deploy`

```text
potj-deploy/
├── charts/
│   ├── potj-gateway/              # Gateway: www/mcp/auth listeners + TLS, §4.6
│   ├── potj-idm/                  # Keycloak CR, its database, HTTPRoute for auth.<domain>, realm config
│   └── prompts-on-the-job/        # the application chart (one release = one installation)
│       ├── Chart.yaml
│       ├── values.yaml            # documented defaults, production-oriented
│       ├── values.schema.json     # validates mode switches and required values
│       └── templates/
│           ├── web/               # Deployment, Service, PDB, HPA
│           ├── assets/            # Deployment, Service
│           ├── setup/             # db-init and setup Jobs (Helm hooks), §4.3
│           ├── mcp/               # Deployment, Service, PDB, HPA
│           ├── valkey/            # StatefulSet, Service
│           ├── postgres/          # CNPG Cluster + roles (mode=cnpg) / nothing (mode=external)
│           ├── httproutes.yaml    # www + mcp, attached to the Gateway
│           ├── networkpolicies.yaml
│           ├── secrets.yaml       # only when not using existingSecret
│           └── tests/             # helm test: health of web + mcp
├── platform/
│   ├── cnpg/                      # pinned CloudNativePG operator (cluster-scoped)
│   └── keycloak-operator/         # pinned Keycloak operator CRDs + deployment (cluster-scoped)
├── realm/
│   ├── potj.yaml                  # realm config as code (keycloak-config-cli), all environments
│   └── local-users.yaml           # test users, local only
├── environments/
│   ├── local/
│   │   ├── {gateway,idm,app}.yaml # *.potj.localhost, CNPG
│   │   └── municipalities.yaml    # two test municipalities, §6.4
│   └── production/
│       ├── {gateway,idm,app}.example.yaml
│       └── municipalities.example.yaml # the real lists are in a private repository, §6.4
├── scripts/
│   ├── dev-up.sh                  # cluster-up (haven-container) → registry → operators → idm → app
│   └── trust-ca.sh                # export haven-ca and trust it on the host
├── ci/
└── README.md
```

Operators live outside both charts: they are cluster-scoped (one per
cluster, not one per release). Keycloak is a release of its own
(`potj-idm`) next to the application release, in the same namespace and
from the same repo: it has a different lifecycle (upgraded and backed up on
its own schedule, must be up before the app installs, holds the
per-municipality realm configuration), and keeping it separate means an app
rollback never touches the IdM. The Gateway is a third, small release
(`potj-gateway`), installed first, that both attach their routes to (§4.6).

## 4. Components

### 4.1 Web (Django / daphne)

- `Deployment`, image `prompts-on-the-job:server`, command `web`, 2 replicas
  by default. Multiple replicas are safe: sessions are in the database,
  WebSocket fan-out goes through the Channels layer on Valkey.
- Env from a ConfigMap (`HOST=www.<domain>`, language, mail host,
  `KIK_REQUIRE_OIDC=yes`, `OIDC_ISSUER`, `OIDC_PKCE`) and a Secret
  (`KIK_SECRET_KEY`, `KIK_OS_SECRET_KEY`, `OIDC_CLIENT_SECRET`,
  `KIK_LLM_API_KEY`, mail password, DB credentials).
- `KIK_TENANCY=schemas` is part of the image (`ENV` in the Containerfile),
  not of the deployment: every PotJ installation uses schema tenancy, and
  changing it on an existing database would break it. Today it is only in
  `.env.example`; §9 moves it into the Containerfile.
- `KIK_DATABASE_*` use the read/write `potj_app` role (§5.3), from the CNPG
  role secret or an `existingSecret` for managed. The web pods never get the
  admin credentials.
- Runtime hub creation is moved out of the web process (§4.7).
- `/srv/data`: a `ReadWriteMany` PVC (SeaweedFS locally, provider RWX class in
  production) shared by all replicas for `media/`. Check whether the built
  stylesheet must be in `/srv/data` at runtime or can stay in the image; if
  the latter, only `media/` needs the volume.
- Probes: TCP on 8000 until Kik-OS has a health endpoint (see §9).
- Pod security `restricted`: non-root (the image already runs as `potj`),
  drop all capabilities, `seccompProfile: RuntimeDefault`,
  `readOnlyRootFilesystem` with an `emptyDir` on `/tmp` if daphne/uv allow it.
- Behind the gateway: `SECURE_PROXY_SSL_HEADER` is already set; daphne runs
  with `--proxy-headers`. The gateway must set `X-Forwarded-Proto`/`-For`,
  which Traefik and the common implementations do by default.

### 4.2 Assets (nginx)

- `Deployment` of `prompts-on-the-job:assets`, 2 replicas, unprivileged nginx
  (port 8080, needs a small change to the image or the
  `nginxinc/nginx-unprivileged` base).
- An HTTPRoute rule sends `www.<domain>/assets/` here and sets the
  `Cache-Control` header the compose file sets, with the standard
  `ResponseHeaderModifier` filter.
- The web and assets images come from the same build and must carry the same
  tag; the chart uses one `image.tag` for both.

### 4.3 Setup job

Replaces compose's `setup` service. Runs as the **admin role** (§5.3), in
this order:

1. `migrate` (the central `public` schema);
2. `potj_hubs_sync` with the municipality list (§4.7): creates new hubs and
   their schemas, migrates every hub schema, deactivates removed hubs;
3. grants `USAGE` on every hub schema to `potj_app` and `potj_mcp` (§5.4);
4. `kik_setup` for the first administrator and the language model. Its hub
   options (`KIK_HUB_NAME`, `KIK_HUB_SLUG`) are not used: hubs come from the
   list.

`collectstatic --clear` is not needed in Kubernetes because the assets image
already holds the static files; the entrypoint gets a switch to skip it (or
a separate `k8s-setup` command).

#### Ordering: Helm hook Job with a wait-only init container

- The setup Job is a `post-install,pre-upgrade` Helm hook. On first install
  the normal resources (Secrets, CNPG `Cluster`, Valkey) are created first,
  then the Job runs. On upgrade it migrates before any new pod starts; a
  failed migration aborts the upgrade and the old pods keep serving.
- Web and MCP pods get an init container that only **waits** until
  migrations are applied (`migrate --check` as the app role, in a loop). It
  never migrates, so it needs no admin credentials. On first install this
  holds the pods until the post-install Job is done.
- Admin credentials exist only in the Job's pod.
- The Job is kept until the next run (`hook-delete-policy:
  before-hook-creation`) so its logs can be read after a failure.
- Migrations are bound by `helm --timeout`; set it to allow for the
  slowest expected migration.

Migrations must stay backwards compatible for one release
(expand/contract), because old pods keep running against the migrated
schema during a rolling update.

#### Database initialisation

Before the setup Job (lower hook weight), a `db-init` Job does what needs
more than the admin role, or must exist before the first migration:

- `CREATE EXTENSION IF NOT EXISTS vector` (pgvector, needed later) in
  `public`. Hub connections use `search_path=<hub>,public`, so every hub
  schema can use the `vector` type without its own copy.
- The default privileges of §5.3 (`potj_admin` may set these for itself;
  they are here so they exist before the first table).
- The grants of §5.3 on everything that already exists, so the same Job
  also brings an existing database up to date.

Creating an extension needs a superuser unless the server marks it as
trusted. In CNPG mode the Job uses the cluster's superuser secret. In managed
mode we assume our admin account can create the extension (the provider
offers pgvector and allows us to create it). All statements are idempotent
(`IF NOT EXISTS`, `GRANT` repeated).

### 4.4 MCP server (gomcp)

- New `Containerfile` in the gomcp repo: `golang` build stage, `CGO_ENABLED=0`,
  distroless `static:nonroot` runtime. CI there builds and pushes to ghcr.io.
- `Deployment`, 2 replicas, `TRANSPORT=sse`, `PORT=8000`,
  `URL=https://mcp.<domain>/`, `ISSUER`, `AUDIENCE`, `DSN` for the read-only
  `potj_mcp` role. `mcp.database.target: replica | primary` picks the
  endpoint (§5.5).
- Needs a `/healthz` endpoint for probes (gomcp change).
- Startup depends on the issuer being reachable (JWKS fetch); use a generous
  `startupProbe` and let Kubernetes restart it rather than adding retry logic
  first.
- Stateless; HPA on CPU.

### 4.5 Valkey (always ours)

- Single-replica `StatefulSet` running `valkey/valkey` (pinned), no
  persistence (cache + Channels layer only; losing it drops cache and
  in-flight socket messages, nothing durable).
- Password via Secret; `KIK_REDIS_URL=redis://:<pw>@<release>-valkey:6379/0`.
- NetworkPolicy: only web pods may connect.
- Our own template rather than a third-party chart (Bitnami's catalog is no
  longer freely usable; the official valkey chart is an option if we later
  want replication/Sentinel, but channels_redis needs a single primary anyway).

### 4.6 Gateway API and TLS

Routing uses the Kubernetes **Gateway API** (`Gateway` + `HTTPRoute`), not
`Ingress` or Traefik CRDs, so the charts work with any conformant
implementation: Traefik locally, whatever the managed platform provides in
production.

- **`potj-gateway` chart**, installed first: one `Gateway` per installation
  with an HTTPS listener per host (`www`, `mcp`, `auth`) plus an HTTP
  listener that only redirects to HTTPS. `gatewayClassName` is a value.
  cert-manager issues the certificates from the
  `cert-manager.io/cluster-issuer` annotation on the Gateway (cert-manager's
  Gateway API support must be on, §9). The issuer is a value:
  - **Local: no ACME.** haven-container already has the `haven-ca`
    ClusterIssuer, a cert-manager **CA issuer** backed by a self-signed root
    that cert-manager generates in the cluster. It signs certificates for
    `*.potj.localhost` directly, offline, with no challenge. The browser
    trusts them once `scripts/trust-ca.sh` has added the root to the host's
    trust store, and the pods through the `extraCA` Secret (§6.3). The root
    is new for every cluster, so the trust step is repeated after
    `cluster-up`.
  - **Production:** an ACME issuer (Let's Encrypt, HTTP-01 through the
    Gateway or DNS-01), or the issuer the platform provides.
- If the platform provides a shared Gateway instead, `potj-gateway` is not
  installed; both releases take `gateway.parentRefs` (name, namespace,
  section names) and attach their routes to it. The platform's Gateway must
  then allow routes from our namespace (`allowedRoutes`) and hold our
  certificates.
- **Routes** (all core Gateway API features):
  - `www`: `/assets/` → assets (with `ResponseHeaderModifier`), `/` → web.
  - `mcp`: `/` → mcp.
  - `auth`: `/` → Keycloak, in the `potj-idm` release.
  - Optional `<domain>` → `www.<domain>` with a `RequestRedirect` filter,
    off by default because the apex may be served elsewhere.
- WebSockets (daphne) and Streamable HTTP (MCP) need nothing beyond a
  plain HTTPRoute; check request timeouts on the platform's implementation
  for long-lived MCP streams.
- Anything outside the core API (rate limiting, IP allowlists) is optional
  and implementation-specific: a `filters` value per route that accepts
  `ExtensionRef` filters, e.g. a Traefik `Middleware` locally. The charts
  work without them.

### 4.7 Hub provisioning

Hubs, and with them their schemas, exist only through the municipality list
(§6.4). Nothing creates a hub at runtime:

- kik-oidc today creates a hub on a municipality's first sign-in
  (`kik_oidc.hubs.ensure_hub` → `kik_os.project.hubs.provision`: `CREATE
  SCHEMA` and `migrate` inside the web request). It gets a switch to turn
  this off (`KIK_OIDC_CREATE_HUBS=no`). A sign-in for an unknown or inactive
  hub is refused with a clear "your organisation is not yet available" page.
  This also means the web pods never need DDL rights.
- The setup Job (§4.3) runs a new idempotent `potj_hubs_sync` command (in
  prompts-on-the-job) against the list: create missing hubs, create and
  migrate their schemas, update names, deactivate hubs that are no longer
  listed. It never drops a schema.
- Onboarding a municipality is therefore: change the list, `helm upgrade`
  (§6.4). The `pre-upgrade` hook provisions the hub before the new pods
  start.

## 5. PostgreSQL

### 5.1 Mode switch

```yaml
postgresql:
  mode: cnpg            # cnpg | external
  cnpg:
    instances: 3        # primary + 2 replicas; replicas back the -ro service
    storage: {size: 10Gi, storageClass: ""}   # "" = cluster default
    backup: {enabled: false, s3: {...}}
  external:
    host: ""            # primary (read/write)
    replicaHost: ""     # read replica; required when mcp.database.target=replica
    port: 5432
    database: potj
    sslmode: verify-full
    caSecret: ""                         # provider CA
    adminUserSecret: potj-db-admin       # keys: username, password
    appUserSecret: potj-db-app
    mcpUserSecret: potj-db-mcp
mcp:
  database:
    target: replica     # replica | primary
```

`values.schema.json` makes the `external` keys required when
`mode: external`, and `replicaHost` required when `target: replica`.

### 5.2 Self-managed: CloudNativePG

Operator: **CloudNativePG** (CNCF project, declarative roles and databases,
built-in backups to S3, the most common choice in Common Ground
installations). Alternatives considered: Zalando postgres-operator (older,
Patroni-based), Crunchy PGO (heavier, licensing of images).

- Operator installed once per cluster from `platform/cnpg` (pinned chart
  version), not by the application chart.
- The chart renders a `Cluster` with `bootstrap.initdb` (database `potj`,
  owner `potj_admin`), `managed.roles` for `potj_app` and `potj_mcp` (each
  with a password Secret), `enableSuperuserAccess: true` for the `db-init`
  Job only, and anti-affinity across nodes (3 agents in k3d, 3 instances).
- Storage: `storageClass` is a value. Locally it stays empty, so the
  SeaweedFS default class is used. Production sets the platform-provided
  class. SeaweedFS is a network filesystem and slow under Postgres, which is
  acceptable for development; CI uses the same setup, so the timeouts in CI
  must allow for it.
- Backups: CNPG barman-cloud plugin to S3. Locally SeaweedFS has an S3 API,
  which lets us test backup and restore in the dev cluster.
- CNPG's role secrets have a `uri` key with a `postgresql://` URL, which
  gomcp accepts directly (with the host swapped for the `-ro` service when
  `target: replica`).

### 5.3 Database roles

| Role | Rights | Used by |
| --- | --- | --- |
| `potj_admin` | Owner of database `potj`, all schemas and tables; `CREATE` on the database | Setup Job (§4.3); `db-init` uses the superuser where it must |
| `potj_app` | `CONNECT`; `USAGE` on all schemas; `SELECT, INSERT, UPDATE, DELETE` on tables; `USAGE, SELECT, UPDATE` on sequences; no DDL | Web pods |
| `potj_mcp` | `CONNECT`; `USAGE` on all schemas; `SELECT` on tables; nothing else | gomcp |
| `keycloak` | Owner of its own database | Keycloak (§6.2) |

Keycloak's database follows the same `postgresql.mode`: in CNPG mode a
separate `Cluster` owned by the `potj-idm` release (independent backups and
upgrades), in external mode a second database on the managed server.

Because migrations run as `potj_admin`, every table belongs to it. The app
and MCP roles get their table rights through default privileges, set once by
`db-init` and not limited to a schema, so they cover tables in hub schemas
that do not exist yet:

```sql
ALTER DEFAULT PRIVILEGES FOR ROLE potj_admin
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO potj_app;
ALTER DEFAULT PRIVILEGES FOR ROLE potj_admin
  GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO potj_app;
ALTER DEFAULT PRIVILEGES FOR ROLE potj_admin
  GRANT SELECT ON TABLES TO potj_mcp;
```

`db-init` also grants these rights on everything that already exists
(`public` and existing hub schemas), so the same Job upgrades an existing
database.

Risk to check early: anything in Kik-OS that does DDL at runtime (besides
hub provisioning) breaks with `potj_app`. The CI end-to-end test (§11)
runs the web pods as `potj_app` to catch this.

### 5.4 Grants on hub schemas

Default privileges cover tables, not the schema itself: a hub schema also
needs `USAGE` for `potj_app` and `potj_mcp`. Because every hub schema is
created by the setup Job (§4.7), the same Job grants it, right after
`potj_hubs_sync`:

```sql
-- for every hub schema; potj_admin owns it, so no extra rights are needed
GRANT USAGE ON SCHEMA "<hub schema>" TO potj_app, potj_mcp;
```

The list of schemas comes from the hub table (`potj_hubs_sync` can print
them, or take `--grant-usage-to potj_app,potj_mcp`). The step is
idempotent and covers all hubs on every run, so a missed grant heals on the
next upgrade. No event trigger is needed, so no superuser is needed for it
either; this also avoids depending on event-trigger support in the managed
service.

### 5.5 Read replica for MCP

- Default `mcp.database.target: replica`. CNPG: the `<cluster>-ro` Service
  (replicas only). Managed: `external.replicaHost`.
- `target: primary` for test environments, or a production environment
  without a replica: the `-rw` Service or `external.host`.
- Consequences of the replica: MCP sees changes after replication lag
  (normally under a second), including new hubs. MCP queries are short,
  so cancellations from conflicts with replay on the standby are unlikely.
  Leave `hot_standby_feedback` off unless they show up.
- Locally `instances: 3` gives two replicas, so the default works in k3d.

## 6. Identity (one IdM for web and MCP)

Both services trust the same issuer: the PotJ Keycloak realm on
`https://auth.<domain>/realms/potj` (ADR-001). We run this Keycloak
ourselves, locally and in production, with the same release.

### 6.1 Realm configuration

Kept as code in `realm/potj.yaml` and applied by keycloak-config-cli (a Job
in the `potj-idm` release, run on every upgrade). The operator's
`KeycloakRealmImport` only creates a realm once and never updates it, so it
is not enough for production. Municipalities are generated from the
municipality list (§6.4) and applied by the same Job.

- Client `potj-web`: confidential, authorization code + PKCE, redirect URIs
  `https://www.<domain>/oidc/callback`, post-logout
  `https://www.<domain>/oidc/logged-out`.
- Client scope `prompt:read` and an **audience mapper** that puts
  `prompt-gallery-api` (gomcp's `AUDIENCE`) in access tokens requested with
  that scope.
- Protocol mapper adding the `organization` claim (hub slug) to ID token,
  access token and UserInfo.
- Dynamic Client Registration enabled for MCP clients, with a policy limiting
  allowed scopes and redirect URIs.
- Local: test users per hub (`realm/local-users.yaml`), e.g. two hubs to
  exercise schema tenancy.
- Client secret for `potj-web`: generated once into a Secret that both the
  config-cli Job and the web release read, so there is no copying by hand.

### 6.2 Keycloak deployment (`potj-idm` chart)

- The official Keycloak operator (`platform/keycloak-operator`, pinned) and
  a `Keycloak` CR: 2 instances (clustered via the operator's headless
  service), `hostname: https://auth.<domain>`, `proxy.headers: xforwarded`
  behind the gateway, health and metrics on the management port.
- HTTPRoute for `auth.<domain>` on the installation's Gateway (§4.6),
  with the operator's own Ingress turned off. The admin
  console (`/admin`) is reachable from the internet, so it is hardened
  rather than hidden:
  - Admins are a small, named group of accounts, each with mandatory
    2FA (WebAuthn or OTP); no shared accounts. The bootstrap admin is
    deleted after the first real admin exists.
  - Admins live in the `master` realm with fine-grained admin permissions:
    view the `potj` realm and manage its users and sessions, nothing else.
    A separate break-glass account has full rights and is not used
    day to day.
  - Brute-force detection on, short admin session lifetimes, admin events
    and login events logged (and shipped to Loki).
  - Brute-force detection in Keycloak is the protection that always
    applies. Rate limiting on `/admin` and `/realms/master` is added where
    the gateway implementation supports it (an `ExtensionRef` filter, §4.6).
- Code vs. the console: municipalities are onboarded as code (§6.4), and
  keycloak-config-cli owns what it manages, so console edits to those parts
  are overwritten on the next sync. The admins use the console for support
  (users, sessions, login problems, events); their permissions do not
  include editing identity providers or organizations. Changes to
  municipalities go through the municipality list (§6.4); admins and
  developers are the same group for now.
- Database per §5.3. Bootstrap admin credentials from a Secret; replaced by
  a real admin account in the master realm after first start.
- Optimized image: a custom Keycloak image (built in this repo's CI) with
  `kc.sh build` run ahead of time for faster starts. Start with the stock
  image; optimize when start time matters.
- Login pages: the `potj` login theme (`charts/potj-idm/files/theme`) is
  mounted from a ConfigMap, so it needs no custom image. It holds only
  kik-os sign-in markup and links the Django app's own CSS from
  `https://www.<domain>/assets/`, so the pages follow the app's design.
- Install order: `potj-idm` must be ready before the app release, because
  gomcp fails at start when it cannot fetch JWKS and kik-oidc fetches
  discovery on first login.

### 6.3 The local-hostname problem

The issuer URL must be byte-identical for the browser and for the pods
(Django fetches discovery and tokens, gomcp fetches JWKS and checks `iss`).
With k3d, the browser reaches Traefik at `https://auth.potj.localhost:8443`,
while inside the cluster `*.localhost` resolves to the pod itself and port
8443 does not exist. Plan:

1. CoreDNS rewrite (k3s `coredns-custom` ConfigMap) mapping
   `*.potj.localhost` to the Traefik Service that serves the Gateway.
2. An extra Service port 8443 on that Traefik Service so the in-cluster URL
   with `:8443` works unchanged. Alternative: map host ports 80/443 in k3d (needs
   privileged ports on the host; works with Docker Desktop/OrbStack, needs
   checking on Colima) and drop the custom port everywhere.
3. Pods trust `haven-ca`: the chart takes an optional `extraCA` Secret,
   mounted and exposed via `SSL_CERT_FILE` (Go and Python/httpx/requests),
   plus `REQUESTS_CA_BUNDLE` for Authlib.
4. `scripts/trust-ca.sh` exports `haven-ca` and adds it to the macOS keychain
   (or the Linux trust store) so browsers accept the certificates.

This touches haven-container (CoreDNS rewrite, Traefik port, Gateway API);
those changes go there, not in the new repo.

### 6.4 Onboarding a municipality as code

Onboarding touches two systems: Keycloak (the municipality's IdM and how its
users get the `organization` claim) and Kik-OS (the hub and its schema).
Both are driven from one file per environment,
`<env>/municipalities.yaml` in the private repository
`prompts-on-the-job/municipalities`, passed to both releases:

```yaml
municipalities:
  - slug: leiden                  # hub slug, organization claim, schema name
    name: Gemeente Leiden
    active: true
    emailDomains: [leiden.nl]     # routes sign-in to the right IdM
    administrators: [beheerder@leiden.nl]  # the hub's first administrators
    idp:
      type: oidc                  # oidc | saml
      issuer: https://login.microsoftonline.com/<tenant>/v2.0
      clientId: 0000-...
      clientSecretRef: {name: idp-leiden, key: clientSecret}
```

- **Secrets stay out of git.** Each municipality's IdP client secret is a
  Kubernetes Secret (§7), referenced by name.
- **Keycloak side** (`potj-idm` release): the keycloak-config-cli Job turns
  each entry into the municipality's Keycloak configuration (see the realm
  model below), including the identity provider, its mappers and the
  `organization` claim.
- **Kik-OS side** (app release): the setup Job (§4.3, §4.7) creates and
  migrates the hub.
- **Order**: on a change, `helm upgrade` both releases, hubs first. Until
  the hub exists the IdP may already work, but kik-oidc refuses the sign-in
  cleanly. Removing a municipality deactivates hub and IdP and deletes no
  data.
- **One pull request** onboards a municipality: the list entry plus the
  Secret (or its External Secret). Review and audit trail come from git.
  CI validates the file (schema, unique slugs, slug rules from
  `kik_oidc.hubs._valid`).

#### Realm model: one realm with Organizations, or a realm per municipality

ADR-001 says a realm per municipality. Since Keycloak 26 there is also
**Organizations**: one realm, one organization per municipality with its
own linked IdP and email domains, identity-first sign-in that routes a user
to their municipality's IdM by email domain, and a built-in `organization`
claim.

| | One realm + Organizations | Realm per municipality (ADR-001) |
| --- | --- | --- |
| Issuer | One: `auth.<domain>/realms/potj` | One per municipality: `auth.<domain>/realms/<slug>` |
| kik-oidc | Works as is (one client); with the organization mapper configured to emit a plain string | Multi-issuer: pick the realm before sign-in (hub in the URL or a chooser), one client per realm |
| gomcp | Works as is (one issuer, one JWKS) | Accept a list of issuers, JWKS per realm, organization from the issuer |
| MCP discovery | One protected-resource document, one authorization server, one DCR endpoint | One authorization server per realm, so an MCP URL per municipality (`mcp.<domain>/<slug>/mcp`) |
| Isolation | Shared realm settings, separated by organization | Full: own settings, keys, sessions, admins per realm |
| Onboarding as code | An organization + IdP per entry | A realm + client + IdP per entry |

**Decision:** one realm with Organizations. It keeps a single
issuer for both services, which is what this plan, kik-oidc and gomcp assume,
and it gives the routing by email domain that a multi-municipality sign-in
needs anyway. ADR-001 is updated accordingly. To verify in phase 3: that
the pinned keycloak-config-cli version supports organizations. If it
doesn't, the same entries are applied by the Keycloak Terraform provider or
a small admin-API script in the same Job.

## 7. Secrets and configuration

- Every secret value can come from an `existingSecret` (production: created by
  External Secrets / Sealed Secrets / the provider's vault; the chart does not
  choose).
- When no `existingSecret` is set, the chart generates random values on first
  install and keeps them (`lookup`), which is what local uses. Never for
  `KIK_OS_SECRET_KEY` in production: losing it makes stored OIDC credentials
  unreadable, so production requires it explicitly (schema validation).
- Non-secret settings map 1:1 onto `.env.example`, grouped under `web.config`.
- Private images: `imagePullSecrets` for ghcr.io.

## 8. Images, versions and the schema coupling

- Three images: `prompts-on-the-job` (`server`, `assets` targets, built in the
  prompts-on-the-job repo) and `gomcp` (built in the gomcp repo). Tags are
  immutable (git SHA + semver on release); the chart pins them in `values.yaml`.
- ADR-002 couples gomcp to the Kik-OS schema. The chart's `appVersion` and
  `values.yaml` pin a tested pair; the release notes of this repo record which
  kik-prompts schema version each gomcp version supports. CI (§11) runs both
  against one database so drift fails before release.
- Local: `scripts/dev-up.sh` pulls the published images and imports them
  into k3d; potj-deploy builds no images.

## 9. Changes needed in other repositories

| Repo | Change | Why |
| --- | --- | --- |
| gomcp | Containerfile + CI image publishing | No image yet |
| gomcp | `/healthz` (and DB ping in readiness) | Probes |
| gomcp | Organization from the `organization` claim, not `DepartmentFromScopes` | Same IdM contract as Kik-OS |
| gomcp | Select the hub schema (`search_path` or qualified names) from the organization | `KIK_TENANCY=schemas`; `prompt_prompts` lives per hub |
| gomcp | Implement `SearchPrompts`, complete `GetPromptByID` | Currently stubs |
| prompts-on-the-job | Entrypoint: setup without `collectstatic --clear`; assets image on an unprivileged port | Kubernetes, `restricted` pod security |
| prompts-on-the-job | Publish images to ghcr.io from CI | Production pulls |
| kik-os | Liveness endpoint `/livez` (no host check, auth, hub or database); `/healthz` stays readiness | Probes |
| kik-oidc | Switch to turn off creating hubs on sign-in (`KIK_OIDC_CREATE_HUBS=no`), with a clear "not yet available" page | Hubs come from code, §4.7 |
| kik-oidc | The `organization` claim stays a plain string; Keycloak's organization mapper is single valued | Keycloak Organizations, §6.4 |
| prompts-on-the-job | `potj_hubs_sync`: idempotent create/migrate/deactivate of hubs from a list (PotJ-specific, so not in kik-os) | §4.7, §6.4 |
| kik-os | Entrypoint/settings for separate admin and app credentials (`KIK_DATABASE_*` for the app, admin credentials only in Jobs) | Three roles, §5.3 |
| prompts-on-the-job | `ENV KIK_TENANCY=schemas` in the Containerfile | Tenancy is a property of the image, §4.1 |
| haven-container | Gateway API CRDs (standard channel), Traefik's `kubernetesGateway` provider and GatewayClass, cert-manager `enableGatewayAPI` | §4.6 |
| haven-container | CoreDNS rewrite + Traefik 8443 port (or host 443) | §6.3 |
| prompts-on-the-job (ADR-001) | Align claim name (ADR says `gemeente`, kik-oidc requires `organization`); update the realm model if Organizations is chosen | One contract for both services, §6.4 |

## 10. Decisions and open questions

Decided in review (2026-12-02):

| # | Topic | Decision |
| --- | --- | --- |
| 1 | Repository | `prompts-on-the-job/potj-deploy` |
| 2 | IdM | Our own Keycloak on `auth.<domain>`; admin console on the internet for a small group of admins (§6.2) |
| 3 | Postgres storage | SeaweedFS locally; platform-provided storage class in production (§5.2) |
| 4 | MCP database | Read replica by default; `primary` configurable for test/production (§5.5) |
| 5 | Grants on hub schemas | Granted by the setup Job after `potj_hubs_sync`; no event trigger, because all schemas are created by code (§5.4) |
| 6 | Roles | Three roles: admin (setup/migrations), app (read/write), MCP (read-only) (§5.3) |
| 7 | Media | RWX volume |
| 8 | Tenancy | `KIK_TENANCY` is set in the image, not per deployment (§4.1) |
| 9 | Onboarding | Municipalities as code: Keycloak configuration and hub/schema from one list (§6.4); no hub creation at runtime (§4.7) |
| 10 | Routing | Kubernetes Gateway API, no Ingress or Traefik CRDs (§4.6) |
| 11 | Setup ordering | `post-install,pre-upgrade` hook Job plus a wait-only init container (§4.3) |
| 12 | Realm model | One realm with Keycloak Organizations; ADR-001 to be updated (§6.4) |
| 13 | Extensions | pgvector created by `db-init` in `public`; on the managed service our admin account can create it (§4.3) |
| 14 | Certificates | cert-manager with the `haven-ca` CA issuer locally (no ACME), ACME or platform issuer in production (§4.6) |

Still open:

1. **Gateway in production**: our own Gateway per installation, or routes
   attached to a Gateway the managed platform provides (§4.6).
2. **Secrets in production**: which tool the managed provider offers
   (External Secrets, Sealed Secrets, Vault). Unknown for now; the chart
   supports `existingSecret` everywhere, so this does not block the work.
3. **GitOps**: Helm from CI, or Argo CD / Flux pulling this repo. Unknown
   for now; the hook-based setup works with all three.

## 11. Phases

1. **Skeleton**: new repo; haven-container with Gateway API on;
   `potj-gateway`; chart with web + assets + setup + Valkey + external
   Postgres mode; local values; lint (`helm lint --strict`,
   kubeconform, markdownlint). Deploy against a hand-made Postgres to prove
   the app runs (local login, no OIDC).
2. **CNPG**: operator in `platform/`, `mode: cnpg`, three roles,
   `db-init` (pgvector, default privileges, grants), `-ro` service
   for MCP, anti-affinity; switch local to it. Backup to SeaweedFS S3 and a
   restore drill documented.
3. **Identity**: haven-container DNS/port/CA changes, Keycloak operator,
   `potj-idm` chart on `auth.potj.localhost` with its own CNPG cluster,
   realm as code via keycloak-config-cli (check organizations support), OIDC
   on for web, trust script.
4. **MCP**: gomcp image + health + organization/schema handling; chart
   component, route on `mcp.`, audience/scope in Keycloak; verify with an
   MCP client (token via DCR, `prompt_get` against a seeded prompt).
5. **Onboarding as code**: municipality list and its validation, Keycloak
   generation, `potj_hubs_sync` and hub grants in the setup Job, kik-oidc
   without runtime
   hub creation, web pods without DDL rights; onboard the two local test
   municipalities from the list.
6. **Hardening**: Keycloak admin hardening (§6.2), NetworkPolicies
   (default deny; web → db/valkey/IdM/LLM egress; mcp → db/IdM;
   Jobs → db), PDBs, HPAs, resource requests/limits, pod security
   `restricted` on the namespace, `helm test`.
7. **CI**: on PR, create the haven-container k3d cluster, install CNPG +
   Keycloak + the chart, run an end-to-end check (OIDC sign-in, sign-in for
   a hub added to the list, WebSocket comment update, MCP tool call against
   the replica). Weekly run against the latest pinned images.
8. **Production readiness**: production values example with `mode: external`
   for both releases, runbook (install, upgrade, rollback, rotate secrets,
   restore, Keycloak upgrade, onboarding a municipality), and a first
   deployment to the managed environment.
