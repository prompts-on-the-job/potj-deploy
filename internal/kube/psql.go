package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/run"
)

// Role is a user of the managed database.
type Role struct {
	Name     string
	Database string
	secret   string
	CanWrite bool // the database lets it write
}

// Roles are the users potj sql can connect as.
var Roles = []Role{
	{Name: "mcp", Database: "potj", secret: "potj-db-mcp"},
	{Name: "app", Database: "potj", secret: "potj-db-app", CanWrite: true},
	{Name: "admin", Database: "potj", secret: "potj-db-admin", CanWrite: true},
	{Name: "keycloak", Database: "keycloak", secret: "potj-keycloak-db", CanWrite: true},
}

// FindRole returns the role with this name.
func FindRole(name string) (Role, error) {
	for _, role := range Roles {
		if role.Name == name {
			return role, nil
		}
	}
	return Role{}, fmt.Errorf("unknown role %q: use mcp, app, admin or keycloak", name)
}

// Psql is a psql session in a temporary pod. The database has no public
// address, and this way its password stays in the cluster.
type Psql struct {
	Role   Role
	Write  bool // otherwise PostgreSQL refuses changes in the session
	Pod    string
	TTY    bool
	Args   []string // for psql
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

const (
	dbInitJob  = "potj-db-init"
	dbCASecret = "potj-db-ca"
	// Kubernetes stops the pod after this, also when potj could not delete it.
	psqlSeconds = 3600
)

// Psql runs a session and deletes its pod. If psql fails, the error is a
// run.Error with its exit code; what went wrong is then on Stderr.
func (c *Cluster) Psql(ctx context.Context, p Psql) (err error) {
	database, err := c.database(ctx)
	if err != nil {
		return err
	}
	if _, err := run.Output(ctx, c.Runner, c.Kubectl("get", "secret", p.Role.secret, dbCASecret, "--output", "name")); err != nil {
		return fmt.Errorf("no password for the role %s: %w", p.Role.Name, err)
	}
	manifest, err := json.Marshal(p.manifest(database))
	if err != nil {
		return err
	}

	// Also after a create that was interrupted: the pod may exist by then.
	defer func() {
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		remove := c.Kubectl("delete", "pod", p.Pod, "--ignore-not-found", "--wait=false")
		if _, failed := run.Output(ctx, c.Runner, remove); failed != nil {
			_, _ = fmt.Fprintf(p.Stderr, "Could not delete the pod (%v). Delete it with:\n  %s\n", failed, remove)
		}
	}()
	create := c.Kubectl("create", "--filename", "-")
	create.Stdin = bytes.NewReader(manifest)
	if _, err := run.Output(ctx, c.Runner, create); err != nil {
		return err
	}
	if _, err := run.Output(ctx, c.Runner, c.Kubectl("wait", "--for=condition=Ready", "pod/"+p.Pod, "--timeout=2m")); err != nil {
		if ctx.Err() == nil {
			events := c.Kubectl("get", "events", "--field-selector", "involvedObject.name="+p.Pod)
			events.Stdout, events.Stderr = p.Stderr, p.Stderr
			_ = c.Runner.Run(ctx, events) // only to explain the error
		}
		return fmt.Errorf("the pod did not start: %w", err)
	}

	args := []string{"exec"}
	if p.Stdin != nil {
		args = append(args, "--stdin")
	}
	if p.TTY {
		args = append(args, "--tty")
	}
	session := c.Kubectl(append(append(args, p.Pod, "--", "psql"), p.Args...)...)
	session.Stdin, session.Stdout, session.Stderr = p.Stdin, p.Stdout, p.Stderr
	return c.Runner.Run(ctx, session)
}

// database is where the database is, and an image that has psql.
type database struct{ image, host, port string }

// database reads it from the Job that prepares the database. That is kept
// after every release.
func (c *Cluster) database(ctx context.Context) (database, error) {
	out, err := run.Output(ctx, c.Runner, c.Kubectl("get", "job", dbInitJob, "--output", "json"))
	if err != nil {
		return database{}, fmt.Errorf("can't read the address of the database from the Job %s: %w", dbInitJob, err)
	}
	var job struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Image string `json:"image"`
						Env   []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &job); err != nil {
		return database{}, fmt.Errorf("unexpected answer from kubectl: %w", err)
	}
	var d database
	if containers := job.Spec.Template.Spec.Containers; len(containers) > 0 {
		d.image = containers[0].Image
		for _, variable := range containers[0].Env {
			switch variable.Name {
			case "PGHOST":
				d.host = variable.Value
			case "PGPORT":
				d.port = variable.Value
			}
		}
	}
	if d.image == "" || d.host == "" || d.port == "" {
		return database{}, errors.New("the Job " + dbInitJob + " has no image, PGHOST or PGPORT")
	}
	return d, nil
}

func (p *Psql) manifest(d database) map[string]any {
	type object = map[string]any
	value := func(name, value string) object { return object{"name": name, "value": value} }
	fromSecret := func(name, key string) object {
		return object{"name": name, "valueFrom": object{"secretKeyRef": object{"name": p.Role.secret, "key": key}}}
	}
	readOnly := "on"
	if p.Write {
		readOnly = "off"
	}
	// The namespace enforces the "restricted" pod security standard.
	return object{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": object{
			"name":      p.Pod,
			"namespace": environment.Namespace,
			"labels":    object{"app.kubernetes.io/name": "break-glass"},
		},
		"spec": object{
			"restartPolicy":                 "Never",
			"activeDeadlineSeconds":         psqlSeconds,
			"terminationGracePeriodSeconds": 1,
			"automountServiceAccountToken":  false,
			"securityContext": object{
				"runAsNonRoot":   true,
				"runAsUser":      26,
				"seccompProfile": object{"type": "RuntimeDefault"},
			},
			"containers": []object{{
				"name":    "psql",
				"image":   d.image,
				"command": []string{"sleep", fmt.Sprint(psqlSeconds)},
				"env": []object{
					value("PGHOST", d.host),
					value("PGPORT", d.port),
					value("PGDATABASE", p.Role.Database),
					fromSecret("PGUSER", "username"),
					fromSecret("PGPASSWORD", "password"),
					value("PGSSLMODE", "verify-full"),
					value("PGSSLROOTCERT", "/etc/potj/db-ca/ca.crt"),
					value("PGAPPNAME", p.Pod),
					value("PGCONNECT_TIMEOUT", "10"),
					value("PGOPTIONS", "-c default_transaction_read_only="+readOnly),
					value("PSQL_HISTORY", "/dev/null"),
				},
				"securityContext": object{
					"allowPrivilegeEscalation": false,
					"readOnlyRootFilesystem":   true,
					"capabilities":             object{"drop": []string{"ALL"}},
				},
				"resources": object{
					"requests": object{"cpu": "20m", "memory": "32Mi"},
					"limits":   object{"memory": "128Mi"},
				},
				"volumeMounts": []object{{"name": "db-ca", "mountPath": "/etc/potj/db-ca", "readOnly": true}},
			}},
			"volumes": []object{{"name": "db-ca", "secret": object{"secretName": dbCASecret}}},
		},
	}
}
