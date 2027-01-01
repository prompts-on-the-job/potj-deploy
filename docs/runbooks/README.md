# Runbooks

Step-by-step procedures for operating Prompts on the Job on Scaleway. The
design behind them is in [docs/scaleway.md](../scaleway.md); the OpenTofu
layout in [infra/README.md](../../infra/README.md).

| Runbook | When |
| --- | --- |
| [Initial setup](setup.md) | Once: from an empty Scaleway organisation to production |
| [Upgrade the applications](upgrade-apps.md) | A new prompts-on-the-job release or gomcp build |
| [Change the embedding model](change-embedding-model.md) | The prompt search should use another model |
| [Provision a new municipality](add-municipality.md) | A municipality signs up with its own identity provider |
| [Update a municipality's identity provider](update-idp.md) | A new client secret, client ID, endpoint or scope for a municipality's IdP, or a user's e-mail address changed |
| [Break-glass access](break-glass.md) | An incident needs direct access to the database, or to Keycloak when no administrator can sign in |

Every runbook starts with a summary (when, who, duration, impact), gives
each step a **Check** to pass before going on, says where to **Stop**, and
ends with a checklist. Commands run from the root of the potj-deploy
checkout. Most use `potj`, the command line tool in `cmd/potj`; install it and
set up its credentials with
[setup step 8](setup.md#8-credentials-for-the-environment). `potj --help` lists
its commands. Each one names its environment with `--env`.
