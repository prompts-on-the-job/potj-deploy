# Interfaces between the pieces

The deployment plan is [plan.md](plan.md). This file fixes the contracts
between the repositories so they can be built in parallel. Change it only
together with every side that depends on it.

## Images

Built and published by each repository's release workflow; potj-deploy
builds nothing. Locally `scripts/dev-up.sh` pulls them and imports them into
k3d; on Scaleway the cluster pulls them from ghcr.io. They are public.

| Image | Built from | Listens on |
| --- | --- | --- |
| `ghcr.io/prompts-on-the-job/prompts-on-the-job/server:<version>` | prompts-on-the-job, `container/Containerfile`, target `server` | 8000 (daphne) |
| `ghcr.io/prompts-on-the-job/prompts-on-the-job/assets:<version>` | prompts-on-the-job, `container/Containerfile`, target `assets` | 8080 (unprivileged nginx), serves `/assets/` |
| `ghcr.io/prompts-on-the-job/prompts-on-the-job/embeddings:<version>` | prompts-on-the-job, `container/embeddings/Containerfile`; from release 0.3.0 | 8080 (Text Embeddings Inference), model in the image |
| `ghcr.io/prompts-on-the-job/potj-mcp:<version>` | potj-mcp (gomcp), `Containerfile` | 8000 |

All images run as a non-root numeric UID and work with
`readOnlyRootFilesystem: true` plus an `emptyDir` on `/tmp` (the server
image may also need its data volume on `/srv/data`).

## Server image (Kik-OS / Prompts)

Image `ENV`: `KIK_TENANCY=schemas`, `DJANGO_SETTINGS_MODULE=potj.settings`.

Entrypoint commands (`container/entrypoint.sh`):

| Command | Does | Runs as DB role |
| --- | --- | --- |
| `web` | daphne on 8000 | `potj_app` |
| `k8s-setup` | 1. `migrate` (central); 2. `potj_hubs_sync --file "$KIK_MUNICIPALITIES_FILE" --grant-usage-to "$KIK_GRANT_USAGE_TO"`; 3. `kik_setup` (first admin + LLM; no hub). No `collectstatic`. | `potj_admin` |
| `wait-migrations` | Loops `migrate --check` (every 5 s) until it succeeds, then exits 0 | `potj_app` |
| `update_embeddings --only-missing` | Makes the embeddings prompts lack (hourly CronJob) | `potj_app` |
| `sync_mcp_accesses` | Adds the prompts gomcp counted in Valkey (`PROMPTS_MCP_REDIS_URL`) to `prompts_prompt.mcp_accesses` (CronJob, with gomcp) | `potj_app` |
| `setup` | Unchanged (compose) | — |

The database role is chosen only by `KIK_DATABASE_USER` /
`KIK_DATABASE_PASSWORD`; there are no separate admin variables.

Environment (besides the existing `KIK_*`, see `.env.example`):

| Variable | Meaning |
| --- | --- |
| `KIK_MUNICIPALITIES_FILE` | Path to the municipality list (YAML, below) |
| `KIK_GRANT_USAGE_TO` | Comma-separated roles that get `USAGE` on every hub schema, e.g. `potj_app,potj_mcp` |
| `KIK_OIDC_CREATE_HUBS` | `yes` (default, old behaviour) / `no`: sign-in never creates hubs |
| `PROMPTS_EMBEDDING_URL` | The embeddings server; empty: the prompt search looks at the words only |
| `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE` | Extra CA bundle (local `haven-ca` + system roots) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Collector for the metrics (below), with `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`; empty: none are sent. Only the `web` container gets this and the other `OTEL_*` variables |

HTTP: `GET /livez` → `200 ok` (liveness: no host check, authentication,
hub or database query); `GET /healthz` → `200 ok` (readiness: queries the
database; needs an allowed `Host`). Behind a proxy that sets
`X-Forwarded-Proto`. Both are internal: the gateway answers 404.

### Metrics

With `web.otlp.endpoint` set, `web` pushes OpenTelemetry metrics every 60
seconds with OTLP over HTTP (protobuf). `OTEL_SERVICE_NAME` is `potj-web`
(label `job` in Prometheus) and `service.instance.id` is the pod's name
(label `instance`). Older releases ignore the variables.

| Metric | Attributes |
| --- | --- |
| `http.server.request.duration` | `http.request.method`, `http.route`, `http.response.status_code` |
| `db.client.operation.duration` (PostgreSQL) | `db.system.name` (`postgresql`), `db.operation.name`, `error.type` |
| `db.client.operation.duration` (Redis) | `db.system` (`redis`), `db.operation.name`, `error.type` |
| `db.client.connection.create_time` | `error.type` |
| `redis.client.errors` | `error.type` |
| `mcp.client.operation.duration` | `mcp.method.name`, `gen_ai.tool.name`, `server.address`, `error.type` |
| `gen_ai.client.operation.duration` | `gen_ai.operation.name` (`chat`, `embeddings`), `gen_ai.request.model`, `kik_os.llm.prompt` (`chat` only), `error.type` |
| `gen_ai.client.operation.time_to_first_chunk` | `gen_ai.request.model`, `kik_os.llm.prompt` |
| `kik_os.web.requests` | `kik_os.hub` |
| `kik_os.mcp.client.calls` | `kik_os.hub`, `gen_ai.tool.name` |
| `kik_os.llm.calls` | `kik_os.hub`, `gen_ai.request.model`, `kik_os.llm.prompt` |

redis-py still uses the old name `db.system`. Its durations leave out
`BZPOPMIN`, which waits for messages, and commands that could not connect:
those are only in `redis.client.errors`, once for every retry. `http.route`
is missing when no page matched or the request was answered earlier, such as
the redirect to sign in; `kik_os.hub` is missing outside a hub. `/livez` and
`/healthz` are not measured.

`kik_os.llm.prompt` says what a language model was asked for: the label of its
system prompt. kik-os gives `kiki` to a question to the assistant, and Prompts
labels its own calls `create`, `practice`, `feedback`, `challenge` and
`metadata`; `_OTHER` is a call without a label. Releases before kik-os 0.71.0
send no label.

In Prometheus a dot is an underscore, a duration ends in `_seconds` and a
counter in `_total`: `kik_os_web_requests_total`. The dashboard
`infra/stacks/addons/dashboards/web.json` uses these names. Every sample is
billed, so only the `kik_os.*` counters have the hub, and an attribute never
has an unlimited set of values (an address with ids, SQL).

### `POST /api/prompts/`

Creates a prompt for the token's user; called by gomcp's `prompt_create`
through the gateway (`https://www.<domain>/api/prompts/`). Public path,
CSRF-exempt, no session.

- Authentication: `Authorization: Bearer <access token>` from the potj
  realm: issuer `OIDC_ISSUER`, `aud` contains `OIDC_API_AUDIENCE`
  (`potj-web-api`), `scope` contains `prompt:write`, not expired, signed
  by a key in the realm's JWKS. The user is found by (`iss`, `sub`), or
  created from the claims above on first use; the hub is the
  `organization` claim.
- Request: `Content-Type: application/json`, `{"body": "...", "title":
  "..."}`; `body` required, `title` optional (at most 200 characters).
  What is left out (title, summary, tags, category) is filled in as Save
  on the website does, with the model.
- `201`: `{"id", "title", "summary", "tags", "category", "status"}`; the
  prompt is a draft (private to its owner), recorded as made through MCP.
- `400`: invalid JSON, `body` missing or too long, `title` too long, or no
  title in a hub with the Metadata optimisation off (nothing makes one up).
- `401`: no token, or a token that is invalid, expired or for another
  audience; never a redirect to the sign-in page.
- `403`: no `prompt:write` in `scope`, no usable `organization`, or the
  user may not create prompts in the hub.
- `404`: the endpoint is off (OIDC off), or the Prompts app is not enabled
  in the hub.
- `422`: the body contains personal data (the kinds found are in the
  answer); the website asks the person, an agent cannot be asked.

Environment: `OIDC_API_AUDIENCE` (chart: `web.config`, default
`potj-web-api`).

## Municipality list

One file, passed to both the app release (hubs) and the idm release
(Keycloak organizations). Those of staging and production are in the private
repository `prompts-on-the-job/municipalities`. Unknown keys are ignored by
each consumer.

```yaml
municipalities:
  - slug: leiden            # [a-z0-9-], kik_oidc.hubs rules; hub slug and organization alias
    name: Gemeente Leiden
    active: true            # false: hub deactivated, organization disabled
    emailDomains: [leiden.nl]
    administrators: [beheerder@leiden.nl]  # optional: the hub's first administrators (app only)
    idp:                    # optional locally (test users live in the realm)
      type: oidc
      issuer: https://login.example/...
      clientId: abc
      clientSecretRef: {name: idp-leiden, key: clientSecret}
```

`potj_hubs_sync` creates missing hubs (`name`, `slug`), provisions and
migrates their schemas, updates names, sets `is_active` from `active`, and
deactivates hubs missing from the list. It never drops a schema. It is
idempotent. Hub schema name: `org_` + slug with `-` → `_`.

`administrators` (from the first prompts-on-the-job release after 0.12.1;
older ones ignore it) is a list of e-mail addresses. When `potj_hubs_sync`
creates the hub, or finds it without an administrator, it does this for each
address:

- makes an account without a usable password when there is none, and gives
  it the hub's admin role. kik-oidc links the account at the first sign-in
  whose verified `email` claim is that address, so it must be the address
  the IdP sends, in one of the `emailDomains`. No e-mail is sent;
- gives an existing account that role, unless kik-oidc could not link the
  account or its membership is not active: then it logs a warning and
  skips the address.

A hub that has an administrator is left alone. A listed address that is not
one of them (the role was removed, or the address was listed later) only logs
a warning, on every run. Removing an address from the list revokes nothing.
The idm release ignores the key.

Every address must be in one of the entry's `emailDomains` (exactly: a
subdomain needs its own entry). CI of the private repository refuses any
other; `potj_hubs_sync` skips it with a warning.

## Identity

- Issuer: `https://auth.<domain>/realms/potj` (local:
  `https://auth.potj.localhost:8443/realms/potj`).
- Client `potj-web`: confidential, standard flow, PKCE S256, redirect
  `https://www.<domain>/oidc/callback`, post-logout
  `https://www.<domain>/oidc/logged-out`. Secret in Kubernetes Secret
  `potj-web-oidc` key `clientSecret`.
- Keycloak Organizations enabled; one organization per municipality, alias =
  slug. Default client scope `organization` so ID token, access token and
  UserInfo carry the `organization` claim.
- Sign-in only through the municipality's IdP (`realm.idpOnly`, on except
  in the local cluster): the user gives an e-mail address and is redirected
  to the IdP linked to its domain; `kc_idp_hint=<slug>` skips that step.
  There is no password form. E-mail and names come from the IdP and are
  never asked for: no profile review on the first sign-in, first and last
  name optional, and an e-mail address that already belongs to another
  account is an error, not a link by password. The IdP must send `email`, in
  one of the municipality's `emailDomains` (required with an `idp`).
  Otherwise Keycloak refuses the first sign-in, with a page that says why and
  has no form, and stores nothing. So every new account is a member of the
  municipality's organization and gets an `organization` claim. An account
  from before this check can still lack both.
- The check is in the realm's flow `potj first sign-in` and in one hidden
  user attribute per municipality, `idp-email-<slug>`, whose pattern allows
  only its domains. With `type: saml` there is no such attribute: Keycloak's
  own check then covers the sign-in by e-mail address, but not
  `kc_idp_hint`.
- The username in Keycloak is the e-mail address of the first sign-in, not the
  IdP's `preferred_username`. Accounts from before keep the one they have.
- The e-mail address is stored only when the account is created (sync mode
  IMPORT); a later `email` from the IdP is ignored. Keycloak checks the
  domain only on the first sign-in, so with sync mode FORCE an IdP could
  afterwards give a member an address of another municipality. The chart
  refuses another `idp.config.syncMode`. When an address really changes, an
  administrator
  [edits it in Keycloak](runbooks/update-idp.md#change-a-users-e-mail-address).
- First and last name follow the IdP on every sign-in, through a mapper for
  `given_name` and one for `family_name`. An IdP that sends only `name` sets
  them once, when the account is created. With `type: saml` the chart adds no
  mappers, and Keycloak then takes no names from the IdP.
- The `organization` claim is a plain string holding the slug (the
  organization mapper is single valued, without attributes or ids).
  Consumers refuse any other shape.
- Client scope `prompt:read` (optional scope) with an audience mapper adding
  `prompt-gallery-api` to access tokens. The web client requests it at
  sign-in (`OIDC_SCOPES`), so Kiki can forward the user's access token to
  the MCP server (ADR-004).
- Client scope `prompt:write` (optional scope, "Create prompts through the
  MCP server") with audience mappers adding `prompt-gallery-api` and
  `potj-web-api` to access tokens: gomcp's `prompt_create` forwards the
  user's token to the website (below). MCP clients (DCR) may request it;
  the web client `potj-web` does not get it, so a website session's token
  is never valid at the website's API.
- Neither MCP scope is shown on the consent screen
  (`display.on.consent.screen: "false"`): users would not understand them,
  and the organization, profile and e-mail lines say what is shared. Both
  stay in the token's `scope` claim (`include.in.token.scope: "true"`),
  which gomcp and the website check.
- Every client, DCR clients included, gets the realm's default scopes
  `profile`, `email` and `organization`, so access tokens carry `email`,
  `email_verified`, `given_name`, `family_name`, `name` and
  `organization`. The website needs them to create a user who has never
  signed in there (first use through MCP). A client registered before
  `prompt:write` existed does not have it as an optional scope: delete it
  in Keycloak so the MCP client registers again.
- Local test client `potj-mcp-test`: public, direct access grants on,
  default scopes `prompt:read organization`, optional `prompt:write` —
  local realm only, for automated checks.
- Local test users: `alice@leiden.test` (organization `leiden`),
  `bob@utrecht.test` (organization `utrecht`), password `test` — local only.

## MCP server (gomcp)

Environment: `DSN` (`postgresql://`), `ISSUER`, `AUDIENCE`
(`prompt-gallery-api`), `URL` (`https://mcp.<domain>/`), `WEB_URL`
(`https://www.<domain>`, the base of the `link` of `prompt_get`),
`TRANSPORT=sse`, `PORT=8000`, `METRICS_PORT=9464`, optional `SSL_CERT_FILE`,
`PROMPTS_EMBEDDING_URL` (as for the app),
`REDIS_URL` (Valkey: `prompt_get` counts each prompt in the hash
`mcp_prompt_access`) and `WEB_API_URL` (base of `POST /api/prompts/`;
the chart leaves it unset, so it is `WEB_URL`: through the gateway, which
the NetworkPolicies allow as for `auth.<domain>`).

`prompt_create` (needs scope `prompt:write`; HTTP transport only, stdio has
no user token): input `body` (required) and `title` (optional); forwards
the caller's bearer token to `POST /api/prompts/` and answers with the
created prompt plus its `link`. Until the website has the endpoint the
tool answers that creating prompts is not available.

HTTP: `GET /healthz` → 200 without DB; `GET /readyz` → 200 when the DB
answers a ping. `/mcp` and `/.well-known/oauth-protected-resource` as now.
The gateway only forwards those last two; a new public path must be added to
the HTTPRoute. From 1.2.0 `GET /metrics` on its own port (`METRICS_PORT`,
9464) has metrics in the Prometheus format; only
`networkPolicy.metricsPeers` can reach it.

Organization comes from the `organization` claim (rules above); queries run
in schema `org_<slug>` (`SET LOCAL search_path` in a transaction, or
qualified names). A token without a usable organization gets 403.

## Database roles

`potj_admin` (owner, migrations), `potj_app` (DML only), `potj_mcp`
(SELECT only). See plan §5.3. pgvector is created by `db-init` in `public`.

## Local cluster (haven-container)

- Gateway API CRDs (standard channel) installed; GatewayClass `traefik`.
- Traefik Gateway listeners: HTTP on port 8000, HTTPS on port 8443 (Traefik
  entrypoint ports). Charts take listener ports as values.
- From the host: `http://*.localhost:8080`, `https://*.localhost:8443`.
- In the cluster: names in `localAccess.clusterDomains` (default
  `potj.localhost`) resolve to the ClusterIP Service
  `traefik-cluster.haven.svc` (80/8080 → web, 443/8443 → websecure), so
  `https://<name>.potj.localhost:8443` works from pods as from the host.
  Exception: curl resolves `*.localhost` to 127.0.0.1 itself and ignores
  DNS; in-pod curl needs
  `--connect-to ::traefik-cluster.haven.svc.cluster.local:`.
- cert-manager has Gateway API support on; ClusterIssuer `haven-ca` signs
  certificates for Gateway listeners. The CA certificate is in Secret
  `haven-ca-root` (key `ca.crt`) in namespace `haven`.
