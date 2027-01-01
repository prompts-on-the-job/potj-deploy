package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/credentials"
	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/kube"
	"promptsonthejob.nl/deploy/internal/run"
)

func (a *App) sql() *cli.Command {
	return &cli.Command{
		Name:      "sql",
		Usage:     "open a psql session on the database (docs/runbooks/break-glass.md)",
		ArgsUsage: "[-- PSQL_ARGUMENT...]",
		Description: "Runs psql in a temporary pod, so the password stays in the cluster. The pod is\n" +
			"deleted when psql ends, and stopped after an hour in any case. Roles:\n\n" +
			"  mcp       application data, can only read (default)\n" +
			"  app       application data, rows (default with --write)\n" +
			"  admin     application data, owner: rows and schema\n" +
			"  keycloak  Keycloak's database, owner\n\n" +
			"To save a result: potj sql --env staging -- --csv -c 'SELECT 1' > out.csv",
		Flags: []cli.Flag{
			environmentFlag(),
			&cli.StringFlag{Name: "role", Usage: "the database `ROLE`: mcp, app, admin or keycloak"},
			&cli.BoolFlag{Name: "write", Usage: "allow changes; without it the session is read-only"},
			yesFlag(),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			write := cmd.Bool("write")
			name := cmd.String("role")
			if name == "" {
				name = "mcp"
				if write {
					name = "app"
				}
			}
			role, err := kube.FindRole(name)
			if err != nil {
				return err
			}
			if write && !role.CanWrite {
				return fmt.Errorf("the role %s can't write: use --role app or admin", role.Name)
			}
			// psql takes a loose argument as the name of another database.
			args := cmd.Args().Slice()
			if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
				return fmt.Errorf("unexpected argument %q: for a query, use -- -c 'SELECT …'", args[0])
			}
			env, err := a.environment(cmd)
			if err != nil {
				return err
			}
			if write {
				if err := a.confirm(ctx, cmd, env, "a database session that can write, as "+role.Name); err != nil {
					return err
				}
			}
			return a.psql(ctx, env, kube.Psql{
				Role: role, Write: write, Args: args, Stdin: a.Stdin,
				// Only with a terminal on both sides, so output can be redirected.
				TTY: isTerminal(a.Stdin) && isTerminal(a.Stdout),
			})
		},
	}
}

// psql runs a session, and passes on the exit code of psql.
func (a *App) psql(ctx context.Context, env *environment.Environment, session kube.Psql) error {
	mode := "read-only"
	if session.Write {
		mode = "READ-WRITE"
	}
	session.Pod = a.podName()
	session.Stdout, session.Stderr = a.Stdout, a.Stderr
	cluster := a.cluster(env)
	a.notef("Context %s, database %s, role %s, %s\nStarting pod %s/%s\n",
		cluster.Context, session.Role.Database, session.Role.Name, mode, environment.Namespace, session.Pod)
	err := cluster.Psql(ctx, session)
	var failed *run.Error
	if errors.As(err, &failed) && failed.Code > 0 && failed.Stderr == "" {
		return ExitError(failed.Code)
	}
	return err
}

// podName says who uses the pod, and since when.
func (a *App) podName() string {
	user, _ := a.Lookup("USER")
	user = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(user))
	if user == "" {
		user = "unknown"
	}
	return fmt.Sprintf("break-glass-%s-%s-%d", user[:min(len(user), 30)], time.Now().Format("150405"), os.Getpid())
}

func (a *App) backup() *cli.Command {
	return &cli.Command{
		Name:  "backup",
		Usage: "back up a database and wait until that is done",
		Description: "Makes a backup of the managed database, kept 30 days and on staging 7. It goes on\n" +
			"if you stop this command.",
		Flags: []cli.Flag{
			environmentFlag(),
			&cli.StringFlag{
				Name: "database", Usage: "the `DATABASE`: potj or keycloak", Value: "potj",
				Validator: func(name string) error {
					if name != "potj" && name != "keycloak" {
						return fmt.Errorf("unknown database %q: use potj or keycloak", name)
					}
					return nil
				},
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(ctx, cmd); err != nil {
				return err
			}
			env, err := a.environment(cmd)
			if err != nil {
				return err
			}
			c, err := a.credentials(ctx, env)
			if err != nil {
				return err
			}
			return a.Runner.Run(ctx, run.Command{
				Name:   filepath.Join(env.Root, "scripts", "backup-database.sh"),
				Args:   []string{env.Name, cmd.String("database"), "break-glass-" + time.Now().UTC().Format("20060102T150405Z")},
				Env:    append(credentials.Without(a.Environ, "SCW_SECRET_KEY"), "SCW_SECRET_KEY="+c.SecretKey.Expose()),
				Stdout: a.Stdout, Stderr: a.Stderr,
			})
		},
	}
}

// strayAccounts are the accounts of a municipality, or linked to its identity
// provider, with an address outside its domains.
const strayAccounts = `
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
ORDER BY 1, 2`

func (a *App) listStrayAccounts(ctx context.Context, cmd *cli.Command) error {
	if err := noArguments(ctx, cmd); err != nil {
		return err
	}
	env, err := a.environment(cmd)
	if err != nil {
		return err
	}
	role, err := kube.FindRole("keycloak")
	if err != nil {
		return err
	}
	return a.psql(ctx, env, kube.Psql{Role: role, Args: []string{"--pset", "pager=off", "--command", strayAccounts}})
}
