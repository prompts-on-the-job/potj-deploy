package kube

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"promptsonthejob.nl/deploy/internal/run"
	"promptsonthejob.nl/deploy/internal/run/runtest"
)

// The whole pod: the namespace refuses one without the security settings, and
// psql one without the certificate of the database.
const psqlPod = `{
  "apiVersion": "v1",
  "kind": "Pod",
  "metadata": {
    "name": "break-glass-test",
    "namespace": "potj",
    "labels": {"app.kubernetes.io/name": "break-glass"}
  },
  "spec": {
    "restartPolicy": "Never",
    "activeDeadlineSeconds": 3600,
    "terminationGracePeriodSeconds": 1,
    "automountServiceAccountToken": false,
    "securityContext": {
      "runAsNonRoot": true,
      "runAsUser": 26,
      "seccompProfile": {"type": "RuntimeDefault"}
    },
    "containers": [{
      "name": "psql",
      "image": "postgres:17",
      "command": ["sleep", "3600"],
      "env": [
        {"name": "PGHOST", "value": "10.0.0.2"},
        {"name": "PGPORT", "value": "5432"},
        {"name": "PGDATABASE", "value": "potj"},
        {"name": "PGUSER", "valueFrom": {"secretKeyRef": {"name": "potj-db-mcp", "key": "username"}}},
        {"name": "PGPASSWORD", "valueFrom": {"secretKeyRef": {"name": "potj-db-mcp", "key": "password"}}},
        {"name": "PGSSLMODE", "value": "verify-full"},
        {"name": "PGSSLROOTCERT", "value": "/etc/potj/db-ca/ca.crt"},
        {"name": "PGAPPNAME", "value": "break-glass-test"},
        {"name": "PGCONNECT_TIMEOUT", "value": "10"},
        {"name": "PGOPTIONS", "value": "-c default_transaction_read_only=on"},
        {"name": "PSQL_HISTORY", "value": "/dev/null"}
      ],
      "securityContext": {
        "allowPrivilegeEscalation": false,
        "readOnlyRootFilesystem": true,
        "capabilities": {"drop": ["ALL"]}
      },
      "resources": {
        "requests": {"cpu": "20m", "memory": "32Mi"},
        "limits": {"memory": "128Mi"}
      },
      "volumeMounts": [{"name": "db-ca", "mountPath": "/etc/potj/db-ca", "readOnly": true}]
    }],
    "volumes": [{"name": "db-ca", "secret": {"secretName": "potj-db-ca"}}]
  }
}`

func TestPsql(t *testing.T) {
	const kubectl = "kubectl --context c --namespace potj "
	for name, test := range map[string]struct {
		session Psql
		exec    string
	}{
		"terminal": {Psql{TTY: true, Stdin: strings.NewReader("")}, "exec --stdin --tty break-glass-test -- psql"},
		"pipe":     {Psql{Stdin: strings.NewReader(""), Args: []string{"--csv"}}, "exec --stdin break-glass-test -- psql --csv"},
		"no input": {Psql{}, "exec break-glass-test -- psql"},
	} {
		t.Run(name, func(t *testing.T) {
			var manifest string
			runner := &runtest.Runner{Replies: map[string]runtest.Reply{
				kubectl: {},
				kubectl + "get job": {Stdout: `{"spec": {"template": {"spec": {"containers": [{"image": "postgres:17", "env": [
					{"name": "PGHOST", "value": "10.0.0.2"}, {"name": "PGPORT", "value": "5432"}]}]}}}}`},
				kubectl + "create": {Do: func(c run.Command) {
					data, err := io.ReadAll(c.Stdin)
					require.NoError(t, err)
					manifest = string(data)
				}},
			}}
			cluster := &Cluster{Runner: runner, Context: "c"}
			role, err := FindRole("mcp")
			require.NoError(t, err)
			test.session.Role, test.session.Pod = role, "break-glass-test"
			require.NoError(t, cluster.Psql(t.Context(), test.session))
			require.JSONEq(t, psqlPod, manifest)
			require.Equal(t, kubectl+test.exec, runner.Lines()[4])
		})
	}
}
