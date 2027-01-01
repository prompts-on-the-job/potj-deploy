package commands_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/kube"
	"promptsonthejob.nl/deploy/internal/run"
	"promptsonthejob.nl/deploy/internal/run/runtest"
)

const newSecret = "n3w~client.secret"

func TestMain(m *testing.M) {
	kube.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	os.Exit(m.Run())
}

// versions is the part of Secret Manager about the versions of one secret.
type versions struct {
	values  []string
	enabled []bool
}

func (v *versions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	describe := func(i int) map[string]any {
		status := "disabled"
		if v.enabled[i] {
			status = "enabled"
		}
		return map[string]any{"revision": i + 1, "status": status, "created_at": "2026-12-01T12:00:00Z"}
	}
	var answer any
	_, action, _ := strings.Cut(r.URL.Path, "/versions")
	var revision int
	switch {
	case r.Method == http.MethodGet && action == "":
		all := []any{}
		for i := range v.values {
			all = append(all, describe(i))
		}
		answer = map[string]any{"versions": all, "total_count": len(all)}
	case r.Method == http.MethodPost && action == "":
		var request struct {
			Data []byte `json:"data"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		v.values, v.enabled = append(v.values, string(request.Data)), append(v.enabled, true)
		answer = describe(len(v.values) - 1)
	case action == "/latest_enabled/access":
		for i := range v.values {
			if v.enabled[i] {
				answer = map[string]any{"revision": i + 1, "data": []byte(v.values[i])}
			}
		}
	case scan(action, "/%d/disable", &revision):
		v.enabled[revision-1] = false
		answer = describe(revision - 1)
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func scan(text, format string, value *int) bool {
	n, err := fmt.Sscanf(text, format, value)
	return n == 1 && err == nil
}

const simplon = `municipalities:
  - slug: simplon
    name: Simplon
    active: true
    emailDomains: [simplon.example]
    idp:
      clientSecretRef: { name: idp-simplon, key: clientSecret }
`

const hooks = `---
# Source: potj-idm/templates/other.yaml
kind: Pod
metadata: {name: potj-idm-config}
---
# Source: potj-idm/templates/config-cli-job.yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: potj-idm-config
spec: {marker: deployed}
`

func job(condition string) string {
	return `{"status": {"conditions": [{"type": "` + condition + `", "status": "True"}]}}`
}

// idpWorld is staging with the municipality simplon, where everything works.
func idpWorld(t *testing.T) *world {
	t.Helper()
	refreshes := 0
	w := newWorld(t, nil)
	w.versions = &versions{values: []string{"older", "old"}, enabled: []bool{false, true}}
	w.secrets = `{"secrets": [{"id": "33333333-3333-4333-8333-333333333333", "name": "eso-credentials"}, {"id": "44444444-4444-4444-8444-444444444444", "name": "idp-simplon"}], "total_count": 2}`
	for _, env := range []string{"staging", "production"} {
		write(t, filepath.Join(filepath.Dir(w.app.Dir), "municipalities", env, "municipalities.yaml"), simplon)
	}
	w.runner.Replies = map[string]runtest.Reply{}
	external := runtest.Reply{}
	external.Do = func(run.Command) {
		// Kubernetes needs a moment: only the third look has the new time.
		refreshes++
		reply := w.runner.Replies[kubectl+"get externalsecret idp-simplon"]
		reply.Stdout = fmt.Sprintf(`{"status": {"refreshTime": "%d", "conditions": [{"type": "Ready", "status": "True", "reason": "SecretSynced"}]}}`, refreshes/3)
		w.runner.Replies[kubectl+"get externalsecret idp-simplon"] = reply
	}
	external.Stdout = `{"status": {"refreshTime": "0", "conditions": [{"type": "Ready", "status": "True", "reason": "SecretSynced"}]}}`
	w.runner.Replies[kubectl+"get externalsecret idp-simplon"] = external
	w.runner.Replies[kubectl+"annotate externalsecret idp-simplon"] = runtest.Reply{Do: func(run.Command) {
		// External Secrets copies the latest value.
		value := w.versions.values[len(w.versions.values)-1]
		w.runner.Replies[kubectl+"get secret idp-simplon"] = runtest.Reply{
			Stdout: `{"data": {"clientSecret": "` + base64.StdEncoding.EncodeToString([]byte(value)) + `"}}`,
		}
	}}
	w.runner.Replies[helm+"list"] = runtest.Reply{Stdout: `[{"name": "potj-idm", "status": "deployed"}]`}
	w.runner.Replies[helm+"get hooks potj-idm"] = runtest.Reply{Stdout: hooks}
	w.runner.Replies[kubectl+"get job potj-idm-config"] = runtest.Reply{Stdout: job("Complete")}
	w.runner.Replies[kubectl+"delete job potj-idm-config"] = runtest.Reply{}
	w.runner.Replies[kubectl+"create --filename -"] = runtest.Reply{}
	return w
}

// changes are the commands that change the cluster.
func (w *world) changes() []string {
	var lines []string
	for _, line := range w.runner.Lines() {
		for _, verb := range []string{" annotate ", " delete ", " create "} {
			if strings.Contains(line, verb) {
				lines = append(lines, strings.TrimPrefix(line, kubectl))
			}
		}
	}
	return lines
}

func TestRotate(t *testing.T) {
	w := idpWorld(t)
	w.app.Stdin = strings.NewReader(newSecret + "\n")
	created := ""
	w.runner.Replies[kubectl+"create --filename -"] = runtest.Reply{Do: func(c run.Command) {
		data, err := io.ReadAll(c.Stdin)
		require.NoError(t, err)
		created = string(data)
	}}
	require.NoError(t, w.potj(t, "idp", "rotate", "simplon", "--env", "staging"))
	require.Equal(t, []string{"older", "old", newSecret}, w.versions.values)
	require.Equal(t, []bool{false, true, true}, w.versions.enabled, "the old secret stays usable")

	changes := w.changes()
	require.Len(t, changes, 3)
	require.Regexp(t, `^annotate externalsecret idp-simplon force-sync=\d+ --overwrite$`, changes[0])
	require.Equal(t, []string{"delete job potj-idm-config --ignore-not-found", "create --filename -"}, changes[1:])
	// The Job of the release, and only that.
	require.Contains(t, created, "marker: deployed")
	require.NotContains(t, created, "Pod")

	out := w.stdout.String()
	require.Contains(t, out, "Revision 3 of idp-simplon is stored")
	require.Contains(t, out, "https://www.staging.example/")
	require.Contains(t, out, "potj idp secret disable simplon 2 --env staging")
}

func TestRotateChecksFirst(t *testing.T) {
	for want, change := range map[string]func(*world){
		"is pending-upgrade, not deployed": func(w *world) {
			w.runner.Replies[helm+"list"] = runtest.Reply{Stdout: `[{"name": "potj-idm", "status": "pending-upgrade"}]`}
		},
		"already running": func(w *world) {
			w.runner.Replies[kubectl+"get job potj-idm-config"] = runtest.Reply{Stdout: `{"status": {"active": 1}}`}
		},
		"has no Job potj-idm-config": func(w *world) {
			w.runner.Replies[helm+"get hooks potj-idm"] = runtest.Reply{Stdout: "kind: Pod\n"}
		},
		"no such external secret": func(w *world) {
			w.runner.Replies[kubectl+"get externalsecret idp-simplon"] = runtest.Reply{Err: errors.New("no such external secret")}
		},
		"the secret is empty": func(w *world) { w.app.Stdin = strings.NewReader("\n") },
		"this is JSON":        func(w *world) { w.app.Stdin = strings.NewReader(`{"clientSecret": "` + newSecret + `"}`) },
		"more than one line":  func(w *world) { w.app.Stdin = strings.NewReader(newSecret + "\nother\n") },
	} {
		t.Run(want, func(t *testing.T) {
			w := idpWorld(t)
			w.app.Stdin = strings.NewReader(newSecret)
			change(w)
			require.ErrorContains(t, w.potj(t, "idp", "rotate", "simplon", "--env", "staging"), want)
			require.Len(t, w.versions.values, 2)
			require.Empty(t, w.changes())
		})
	}
}

func TestRotateStopsHalfway(t *testing.T) {
	w := idpWorld(t)
	w.app.Stdin = strings.NewReader(newSecret)
	// The cluster keeps the old value.
	w.runner.Replies[kubectl+"annotate"] = runtest.Reply{}
	w.runner.Replies[kubectl+"annotate externalsecret idp-simplon"] = runtest.Reply{}
	w.runner.Replies[kubectl+"get secret idp-simplon"] = runtest.Reply{Stdout: `{"data": {"clientSecret": "b2xk"}}`}
	err := w.potj(t, "idp", "rotate", "simplon", "--env", "staging")
	require.ErrorContains(t, err, "another value for idp-simplon than Secret Manager")
	require.ErrorContains(t, err, "potj idp sync simplon --env staging")
	require.Len(t, w.changes(), 1, "Keycloak must not get the old secret again")
}

func TestProductionNeedsConfirmation(t *testing.T) {
	for _, args := range [][]string{
		{"idp", "rotate", "simplon"}, {"idp", "secret", "set", "simplon"}, {"idp", "sync", "simplon"}, {"idp", "apply"},
		{"idp", "secret", "disable", "simplon", "1"},
	} {
		w := idpWorld(t)
		for command, reply := range w.runner.Replies {
			w.runner.Replies[strings.Replace(command, "potj-staging", "potj-production", 1)] = reply
		}
		w.versions.enabled[0] = true
		w.app.Stdin = strings.NewReader(newSecret)
		err := w.potj(t, append(args, "--env", "production")...)
		require.ErrorContains(t, err, "use --yes", args)
		require.Empty(t, w.changes(), args)
		require.Equal(t, []bool{true, true}, w.versions.enabled, args)
	}
}

func TestSecretList(t *testing.T) {
	w := idpWorld(t)
	require.NoError(t, w.potj(t, "idp", "secret", "list", "simplon", "--env", "staging"))
	require.Regexp(t, `(?s)2 +enabled +\S+ \S+  \(in use\)\n1 +disabled`, w.stdout.String())
}

func TestSecretDisable(t *testing.T) {
	disable := func(w *world, revision string) error {
		return w.potj(t, "idp", "secret", "disable", "simplon", revision, "--env", "staging")
	}
	w := idpWorld(t)
	require.ErrorContains(t, disable(w, "2"), "is the only enabled one")
	require.ErrorContains(t, disable(w, "1"), "revision 1 of idp-simplon is not enabled")
	require.ErrorContains(t, disable(w, "latest"), "is not a revision")

	w.versions.enabled[0] = true
	require.NoError(t, disable(w, "1"))
	require.Equal(t, []bool{false, true}, w.versions.enabled)
	require.NotContains(t, w.stdout.String(), "now the latest")

	w.versions.enabled[0] = true
	require.NoError(t, disable(w, "2"))
	require.Equal(t, []bool{true, false}, w.versions.enabled)
	require.Contains(t, w.stdout.String(), "Revision 1 is now the latest")
	require.Contains(t, w.stdout.String(), "potj idp apply --env staging")
}

func TestApplyFails(t *testing.T) {
	w := idpWorld(t)
	w.runner.Replies[kubectl+"create --filename -"] = runtest.Reply{Do: func(run.Command) {
		w.runner.Replies[kubectl+"get job potj-idm-config"] = runtest.Reply{Stdout: job("Failed")}
	}}
	require.EqualError(t, w.potj(t, "idp", "apply", "--env", "staging"),
		"the Job potj-idm-config failed (potj logs idm-config --env staging)")
}

func TestUnknownMunicipality(t *testing.T) {
	w := idpWorld(t)
	require.ErrorContains(t, w.potj(t, "idp", "sync", "leiden", "--env", "staging"), "leiden is not in the list of staging")
	require.ErrorContains(t, w.potj(t, "idp", "sync", "--env", "staging"), "expected SLUG")
}

func TestMunicipalityAdd(t *testing.T) {
	var issuer string
	server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(response, `{"issuer": %q, "authorization_endpoint": "https://a", "token_endpoint": "https://t", "jwks_uri": "https://k"}`, issuer)
	}))
	defer server.Close()
	issuer = server.URL

	w := idpWorld(t)
	w.app.HTTP = server.Client()
	root := filepath.Dir(w.app.Dir)
	list := filepath.Join(root, "municipalities", "staging", "municipalities.yaml")
	w.runner.Replies["uv run"] = runtest.Reply{}
	args := []string{"municipality", "add", "den-haag", "--env", "staging", "--name", "Gemeente Den Haag",
		"--domain", "denhaag.nl", "--domain", "haag.nl", "--admin", "a@haag.nl", "--issuer", issuer, "--client-id", "0123"}
	require.NoError(t, w.potj(t, args...))
	data, err := os.ReadFile(list)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(data), simplon))
	require.Contains(t, string(data), "emailDomains: [denhaag.nl, haag.nl]")
	require.Contains(t, string(data), `clientId: "0123"`)
	require.Equal(t, []string{"uv run --quiet --no-project --with pyyaml -- " +
		filepath.Join(root, "municipalities", "scripts", "check.sh") + " " + root}, w.runner.Lines())
	require.Contains(t, w.stderr.String(), "no userinfo endpoint")

	require.ErrorContains(t, w.potj(t, args...), "den-haag is already in the list")
	same, err := os.ReadFile(list)
	require.NoError(t, err)
	require.Equal(t, data, same)

	// Without uv the script finds its own Python.
	w.app.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	w.runner.Replies[filepath.Join(root, "municipalities", "scripts", "check.sh")] = runtest.Reply{}
	require.NoError(t, w.potj(t, "municipality", "check"))

	w.stdout.Reset()
	require.NoError(t, w.potj(t, "idp", "discover", issuer))
	require.Equal(t, "      config:\n        authorizationUrl: https://a\n        tokenUrl: https://t\n        jwksUrl: https://k\n", w.stdout.String())
}

func TestMunicipalityRequest(t *testing.T) {
	w := newWorld(t, nil)
	require.NoError(t, w.potj(t, "municipality", "request", "den-haag", "--env", "production"))
	require.Contains(t, w.stdout.String(), "https://auth.production.example/realms/potj/broker/den-haag/endpoint\n")
	require.Contains(t, w.stdout.String(), "https://auth.production.example/realms/potj/broker/den-haag/endpoint/logout_response\n")
	require.ErrorContains(t, w.potj(t, "municipality", "request", "Den Haag", "--env", "production"), "is not a slug")
}

func TestMunicipalityVerify(t *testing.T) {
	w := idpWorld(t)
	w.runner.Replies[kubectl+"get job potj-setup"] = runtest.Reply{Stdout: job("Complete")}
	w.runner.Replies[kubectl+"logs job/potj-setup"] = runtest.Reply{Stdout: "The hub simplon is migrated.\nother\n"}
	require.NoError(t, w.potj(t, "municipality", "verify", "simplon", "--env", "staging"))
	require.Equal(t, 4, strings.Count(w.stdout.String(), "ok    "))
	require.NotContains(t, w.stdout.String(), "other")

	w.runner.Replies[kubectl+"get job potj-setup"] = runtest.Reply{Stdout: job("Failed")}
	w.runner.Replies[kubectl+"logs job/potj-setup"] = runtest.Reply{Stdout: "other\n"}
	require.EqualError(t, w.potj(t, "municipality", "verify", "simplon", "--env", "staging"), "simplon is not ready on staging")
	require.Contains(t, w.stdout.String(), "FAIL  Job potj-setup completed")
}
