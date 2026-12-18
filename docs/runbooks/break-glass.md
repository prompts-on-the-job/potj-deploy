# Runbook: break-glass access

| | |
| --- | --- |
| **When** | An incident that the normal routes (the applications, the Keycloak console, a pull request) can't solve, or can't solve in time |
| **Who** | Someone with the environment's kubeconfig; for production, a second person agrees first and watches any write |
| **Duration** | 5 minutes to get in; a database session ends by itself after an hour |
| **Impact** | None for reading, apart from the load of your queries. A write goes straight to live data, past the application's checks. |
| **Result** | The incident is handled, the access is removed again, and there is a record of what was done |

This access bypasses the applications' permissions: the database holds the
data of every municipality, personal data included. Use the least access
that answers the question:

| You need | Use | Section |
| --- | --- | --- |
| To look at application data | `potj_mcp`, can only read | [2](#2-open-a-database-session) |
| To change application data | `potj_app`, or `potj_admin` for schema changes | [3](#3-change-data) |
| To look at Keycloak's data | `keycloak`, in a read-only session | [2](#2-open-a-database-session) |
| To manage Keycloak when no named administrator can sign in | The break-glass account in the password manager ([setup step 15](setup.md#15-keycloak-administrators)), at `https://auth.<domain>/admin/` | [1](#1-before-you-start) and [5](#5-close-the-access) |

Don't use it for anything that can wait for a pull request. A change to
the cluster itself made by hand is undone by the next `tofu apply`.

## 1. Before you start

1. Open an incident issue or note, outside this public repository if it
   names people or municipalities. Write down who, when, why, which
   environment and which role. Nothing else does this for you: there is no
   complete audit log of cluster or database access.

2. For production, get a second person's agreement and note their name.

3. Select the environment:

   ```sh
   env=staging    # or production
   context=admin@potj-$env
   ```

   Without that context (`kubectl config get-contexts`), get a kubeconfig
   from the platform state, with the credentials of
   [setup step 8](setup.md#8-credentials-for-the-environment):

   ```sh
   export KUBECONFIG=~/.kube/potj-$env
   (umask 077; tofu -chdir=infra/envs/$env/platform output -raw kubeconfig_file > "$KUBECONFIG")
   ```

**Check**: `kubectl --context "$context" -n potj get deploy` lists
`potj-web`.
**Stop** if the context is not the environment you mean.

## 2. Open a database session

PostgreSQL is a Scaleway managed database with a private address only, so
there is no database pod to `exec` into. `scripts/access-sql` starts a
temporary pod with `psql` in the cluster, connects you to it, and deletes
it when you leave:

```sh
scripts/access-sql --context "$context"
```

This session can only read: it uses the role `potj_mcp`, which has no
other rights. For another role, still read-only:

```sh
scripts/access-sql --context "$context" --role keycloak   # Keycloak's database
scripts/access-sql --context "$context" --role admin      # owner of the application data
```

These two roles could write, and only a session setting stops them: don't
turn it off.

The pod reads the password from the Kubernetes Secret, so it never reaches
your terminal or shell history. Kubernetes stops the pod after an hour,
also when your connection is lost.

**Check**: the script names the context, database and role you chose, and
`SHOW transaction_read_only;` says `on`.

Each municipality's hub has a schema of its own, named `org_…`; shared
tables are in `public`:

```text
\dn                             list the schemas
SET search_path TO "org_…";     work in one hub
\dt                             list its tables
\x auto                         wide rows one column per line
```

To save a query result, pass arguments to `psql` after `--`. Treat the file
as personal data and delete it after the incident:

```sh
scripts/access-sql --context "$context" -- --csv -c 'SELECT …' > result.csv
```

## 3. Change data

Only when the application or a migration can't make the change.

1. Make a backup. Restoring one loses everything written since, so it is a
   last resort, not an undo. This needs the credentials of
   [setup step 8](setup.md#8-credentials-for-the-environment):

   ```sh
   instance=$(scw rdb instance list name=potj-$env region=nl-ams -o json | jq -r '.[0].id')
   scw rdb backup create region=nl-ams instance-id="$instance" database-name=potj \
     name="break-glass-$(date -u +%Y%m%dT%H%M%SZ)" \
     expires-at="$(date -u -v+30d +%Y-%m-%dT%H:%M:%SZ)" --wait
     # GNU date: date -u -d '+30 days' +%Y-%m-%dT%H:%M:%SZ
   ```

2. In a read-only session, run the `WHERE` clause in a `SELECT`, and save
   the rows you are about to change in the incident record's private
   storage.

3. Open a session that can write. It uses the role `potj_app`, which can
   change rows; add `--role admin` only for schema changes:

   ```sh
   scripts/access-sql --context "$context" --write
   ```

   **Check**: the script says `READ-WRITE` and names the right context.

4. Make the change in one transaction:

   ```sql
   BEGIN;
   UPDATE … WHERE … RETURNING *;
   -- Right rows, right number? Then COMMIT; otherwise ROLLBACK;
   ```

   **Stop** and `ROLLBACK` if the number of rows is not what the `SELECT`
   gave. Don't leave the transaction open while you think: it holds locks.

5. Put the exact SQL in the incident record. A schema change also needs a
   migration in the application, or the next release may fail on it.

Don't write to Keycloak's database: Keycloak caches what it reads. Use its
admin console with the break-glass account.

## 4. If it fails

**`can't read Job potj/potj-db-init`**: the script takes the database's
address from that Job. Check the context and your access to the cluster.
If the Job itself is gone, the next apply of `apps` that upgrades the
`potj` release makes it again.

**`the pod did not start`**: the script shows the pod's events. No room on
the nodes or an image that can't be pulled are the likely causes.

**`psql` times out**: check that the database is up
(`scw rdb instance list region=nl-ams`).

**`password authentication failed`**: the Kubernetes Secret is behind
Secret Manager. Refresh it and try again (`potj-db-mcp`, `potj-db-app`,
`potj-db-admin` or `potj-keycloak-db`):

```sh
kubectl --context "$context" -n potj annotate externalsecret potj-db-mcp force-sync=$(date +%s) --overwrite
```

**`cannot execute … in a read-only transaction`** or **`permission
denied`**: that is the safeguard; see section 3.

**The session ends with code 137**: the hour is over. Start a new one if
you still need it.

## 5. Close the access

1. Leave `psql` with `\q`; the script deletes the pod.

   **Check**: no pod of yours is left. Delete one that is (after a lost
   connection, for example) with `kubectl delete pod`:

   ```sh
   kubectl --context "$context" -n potj get pods -l app.kubernetes.io/name=break-glass
   ```

2. Delete result files, and a kubeconfig you made only for this.

3. If you used Keycloak's break-glass account, sign out, change its
   password and store the new one in the password manager.

4. If a database password was shown or copied anywhere, treat it as leaked
   and have it replaced. The pod above does not show it unless you print
   its environment.

5. Finish the incident record: what you looked at, what you changed, and
   when the access ended. If personal data was seen or changed, tell
   whoever handles privacy incidents.

6. Open an issue for what would have made this unnecessary.

## Completion checklist

- [ ] Incident record with who, when, why, environment and role
- [ ] Production: a second person agreed, and watched any write
- [ ] Before a write: backup made, old rows saved
- [ ] Exact SQL of every change recorded; migration made for schema changes
- [ ] Pod deleted, result files deleted
- [ ] Keycloak break-glass password changed, if it was used
- [ ] Follow-up issue opened
