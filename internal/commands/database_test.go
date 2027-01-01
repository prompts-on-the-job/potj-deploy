package commands_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/commands"
	"promptsonthejob.nl/deploy/internal/run"
	"promptsonthejob.nl/deploy/internal/run/runtest"
)

const dbInit = `{"spec": {"template": {"spec": {"containers": [{"image": "postgres:17", "env": [
	{"name": "PGHOST", "value": "10.0.0.2"}, {"name": "PGPORT", "value": "5432"}, {"name": "PGUSER", "valueFrom": {}}]}]}}}}`

// pod is what the tests look at in the manifest of the pod.
type pod struct {
	Metadata struct{ Name string }
	Spec     struct {
		ActiveDeadlineSeconds int
		Containers            []struct {
			Image string
			Env   []struct {
				Name, Value string
				ValueFrom   struct{ SecretKeyRef struct{ Name, Key string } }
			}
		}
	}
}

func (p *pod) env(name string) string {
	for _, variable := range p.Spec.Containers[0].Env {
		if variable.Name == name {
			if ref := variable.ValueFrom.SecretKeyRef; ref.Name != "" {
				return ref.Name + "/" + ref.Key
			}
			return variable.Value
		}
	}
	return ""
}

func databaseWorld(t *testing.T) (*world, *pod) {
	t.Helper()
	made := &pod{}
	w := newWorld(t, map[string]runtest.Reply{
		kubectl + "get job potj-db-init": {Stdout: dbInit},
		kubectl + "get secret":           {},
		kubectl + "create --filename -": {Do: func(c run.Command) {
			data, err := io.ReadAll(c.Stdin)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(data, made))
		}},
		kubectl + "wait --for=condition=Ready pod/break-glass-": {},
		kubectl + "exec ":                   {Stdout: "rows\n"},
		kubectl + "delete pod break-glass-": {},
	})
	w.variables["USER"] = "Jan.Jansen"
	return w, made
}

func TestSQL(t *testing.T) {
	for name, test := range map[string]struct {
		args                       []string
		secret, database, readOnly string
		shown                      string
	}{
		"default":        {nil, "potj-db-mcp", "potj", "on", "database potj, role mcp, read-only"},
		"write":          {[]string{"--write"}, "potj-db-app", "potj", "off", "database potj, role app, READ-WRITE"},
		"admin":          {[]string{"--role", "admin"}, "potj-db-admin", "potj", "on", "role admin, read-only"},
		"admin to write": {[]string{"--role", "admin", "--write"}, "potj-db-admin", "potj", "off", "role admin, READ-WRITE"},
		"keycloak":       {[]string{"--role", "keycloak"}, "potj-keycloak-db", "keycloak", "on", "database keycloak, role keycloak, read-only"},
	} {
		t.Run(name, func(t *testing.T) {
			w, made := databaseWorld(t)
			args := append([]string{"sql", "--env", "staging"}, test.args...)
			require.NoError(t, w.potj(t, append(args, "--", "--csv", "-c", "SELECT 1")...))

			require.Regexp(t, `^break-glass-janjansen-\d{6}-\d+$`, made.Metadata.Name)
			require.Equal(t, 3600, made.Spec.ActiveDeadlineSeconds)
			require.Equal(t, "postgres:17", made.Spec.Containers[0].Image)
			require.Equal(t, "10.0.0.2", made.env("PGHOST"))
			require.Equal(t, "5432", made.env("PGPORT"))
			require.Equal(t, test.database, made.env("PGDATABASE"))
			require.Equal(t, test.secret+"/username", made.env("PGUSER"))
			require.Equal(t, test.secret+"/password", made.env("PGPASSWORD"))
			require.Equal(t, "verify-full", made.env("PGSSLMODE"))
			require.Equal(t, "-c default_transaction_read_only="+test.readOnly, made.env("PGOPTIONS"))

			lines := w.runner.Lines()
			require.Equal(t, kubectl+"get secret "+test.secret+" potj-db-ca --output name", lines[1])
			require.Equal(t, kubectl+"exec --stdin "+made.Metadata.Name+" -- psql --csv -c 'SELECT 1'", lines[4])
			require.Equal(t, kubectl+"delete pod "+made.Metadata.Name+" --ignore-not-found --wait=false", lines[5])
			require.Len(t, lines, 6)

			// Only the result goes to a file.
			require.Equal(t, "rows\n", w.stdout.String())
			require.Contains(t, w.stderr.String(), "Context admin@potj-staging, ")
			require.Contains(t, w.stderr.String(), test.shown)
		})
	}
}

func TestSQLRefuses(t *testing.T) {
	for want, args := range map[string][]string{
		"role mcp can't write": {"--env", "staging", "--role", "mcp", "--write"},
		`unknown role "root"`:  {"--env", "staging", "--role", "root"},
		`argument "SELECT 1"`:  {"--env", "staging", "SELECT 1"},
		`argument "other"`:     {"--env", "staging", "--", "other"},
		"use --yes":            {"--env", "production", "--write"},
		`flag "env" not set`:   {"--write"},
	} {
		w, _ := databaseWorld(t)
		require.ErrorContains(t, w.potj(t, append([]string{"sql"}, args...)...), want)
		require.Empty(t, w.runner.Commands, want)
	}
}

func TestSQLDeletesThePod(t *testing.T) {
	remove := kubectl + "delete pod break-glass-"
	// psql fails: its exit code is that of potj.
	w, _ := databaseWorld(t)
	w.runner.Replies[kubectl+"exec "] = runtest.Reply{Err: &run.Error{Name: "kubectl", Code: 3}}
	require.Equal(t, commands.ExitError(3), w.potj(t, "sql", "--env", "staging"))
	require.Contains(t, last(w), remove)

	// The pod does not start.
	w, made := databaseWorld(t)
	w.runner.Replies[kubectl+"wait --for=condition=Ready pod/break-glass-"] = runtest.Reply{Err: &run.Error{Name: "kubectl", Code: 1, Stderr: "timed out"}}
	w.runner.Replies[kubectl+"get events"] = runtest.Reply{Stdout: "ImagePullBackOff"}
	require.EqualError(t, w.potj(t, "sql", "--env", "staging"), "the pod did not start: kubectl: timed out")
	require.Contains(t, w.stderr.String(), "ImagePullBackOff")
	require.Contains(t, strings.Join(w.runner.Lines(), "\n"), "involvedObject.name="+made.Metadata.Name)
	require.Contains(t, last(w), remove)

	// The create fails, but may have made the pod.
	w, _ = databaseWorld(t)
	w.runner.Replies[kubectl+"create --filename -"] = runtest.Reply{Err: errors.New("connection lost")}
	require.ErrorContains(t, w.potj(t, "sql", "--env", "staging"), "connection lost")
	require.Contains(t, last(w), remove)

	// The pod can't be deleted: say how.
	w, _ = databaseWorld(t)
	w.runner.Replies[remove] = runtest.Reply{Err: errors.New("connection lost")}
	require.NoError(t, w.potj(t, "sql", "--env", "staging"))
	require.Contains(t, w.stderr.String(), "Delete it with:\n  "+remove)
}

func TestSQLInterrupted(t *testing.T) {
	w, _ := databaseWorld(t)
	ctx, stop := context.WithCancel(t.Context())
	w.runner.Replies[kubectl+"exec "] = runtest.Reply{Err: context.Canceled, Do: func(run.Command) { stop() }}
	deleted := false
	w.runner.Replies[kubectl+"delete pod break-glass-"] = runtest.Reply{Do: func(run.Command) { deleted = true }}
	w.app.Runner = refuseCancelled{w.runner}
	require.ErrorIs(t, w.app.Command().Run(ctx, []string{"potj", "sql", "--env", "staging"}), context.Canceled)
	require.True(t, deleted, "the pod is also deleted after Ctrl-C")
}

// refuseCancelled is like a real runner: it starts nothing once cancelled.
type refuseCancelled struct{ run.Runner }

func (r refuseCancelled) Run(ctx context.Context, command run.Command) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.Runner.Run(ctx, command)
}

func TestSQLWithoutDatabase(t *testing.T) {
	w, _ := databaseWorld(t)
	w.runner.Replies[kubectl+"get job potj-db-init"] = runtest.Reply{Stdout: `{"spec": {"template": {"spec": {"containers": [{"image": "x"}]}}}}`}
	require.ErrorContains(t, w.potj(t, "sql", "--env", "staging"), "has no image, PGHOST or PGPORT")
	w.runner.Replies[kubectl+"get job potj-db-init"] = runtest.Reply{Err: errors.New("not found")}
	require.ErrorContains(t, w.potj(t, "sql", "--env", "staging"), "from the Job potj-db-init: not found")
	require.Empty(t, w.changes())
}

func TestStrayAccounts(t *testing.T) {
	w, made := databaseWorld(t)
	require.NoError(t, w.potj(t, "municipality", "stray-accounts", "--env", "staging"))
	require.Equal(t, "potj-keycloak-db/username", made.env("PGUSER"))
	require.Equal(t, "-c default_transaction_read_only=on", made.env("PGOPTIONS"))
	session := w.runner.Commands[4]
	require.Contains(t, session.String(), "exec "+made.Metadata.Name+" -- psql --pset pager=off --command '")
	require.Contains(t, session.String(), "federated_identity")
	require.Nil(t, session.Stdin)
	require.Equal(t, "rows\n", w.stdout.String())
}

func TestBackup(t *testing.T) {
	w := newWorld(t, map[string]runtest.Reply{})
	script := filepath.Join(filepath.Dir(w.app.Dir), "scripts", "backup-database.sh")
	w.runner.Replies[script] = runtest.Reply{Stdout: "Backup is ready\n"}
	w.app.Environ = append(w.app.Environ, "SCW_SECRET_KEY=of another environment")
	require.NoError(t, w.potj(t, "backup", "--env", "staging"))
	require.NoError(t, w.potj(t, "backup", "--env", "production", "--database", "keycloak"))
	require.Regexp(t, ` staging potj break-glass-\d{8}T\d{6}Z$`, w.runner.Lines()[0])
	require.Regexp(t, ` production keycloak break-glass-\d{8}T\d{6}Z$`, w.runner.Lines()[1])
	require.Equal(t, []string{"PATH=/bin", "KUBECONFIG=/other", "SCW_SECRET_KEY=" + secretKey}, w.runner.Commands[0].Env)

	require.ErrorContains(t, w.potj(t, "backup", "--env", "staging", "--database", "other"), `unknown database "other"`)
	w.secrets = `{"secrets": [], "total_count": 0}`
	require.ErrorContains(t, w.potj(t, "backup", "--env", "production"), "is it the key of another environment?")
	require.Len(t, w.runner.Commands, 2)
}

func last(w *world) string {
	lines := w.runner.Lines()
	return lines[len(lines)-1]
}
