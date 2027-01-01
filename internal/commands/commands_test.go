package commands_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scaleway/scaleway-sdk-go/scw"
	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/commands"
	"promptsonthejob.nl/deploy/internal/run"
	"promptsonthejob.nl/deploy/internal/run/runtest"
)

const (
	accessKey  = "SCWXXXXXXXXXXXXXXXXX"
	secretKey  = "11111111-1111-4111-8111-111111111111"
	passphrase = "state-passphrase-value"
	llmKey     = "llm-key-value"
)

// world is an App with a checkout, a home directory, a fake Scaleway and fake
// programs.
type world struct {
	app            *commands.App
	runner         *runtest.Runner
	stdout, stderr bytes.Buffer
	home           string
	variables      map[string]string
	secrets        string // the answer of Secret Manager to a list of secrets
	versions       *versions
}

func newWorld(t *testing.T, replies map[string]runtest.Reply) *world {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "infra", "versions.yaml"), "kikos_image_tag: \"0.19.0\" # server\nmcp_image_tag: \"1.8.1\"\n")
	for _, env := range []string{"staging", "production"} {
		write(t, filepath.Join(root, "infra", "envs", env, "platform", "terraform.tfvars"),
			"project_id = \"22222222-2222-4222-8222-222222222222\"\nsettings = {\n  dns_zone = \""+env+".example\"\n}\n")
		write(t, filepath.Join(root, "municipalities", env, "municipalities.yaml"), "municipalities: []\n")
	}
	w := &world{
		runner:  &runtest.Runner{Replies: replies},
		home:    t.TempDir(),
		secrets: `{"secrets": [{"name": "eso-credentials"}], "total_count": 1}`,
		variables: map[string]string{
			"SCW_ACCESS_KEY": accessKey, "SCW_SECRET_KEY": secretKey, "SCW_DEFAULT_ORGANIZATION_ID": "organization",
			"TF_VAR_state_passphrase": passphrase, "TF_VAR_llm_api_key": llmKey, "SHELL": "/bin/testsh",
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		if w.versions != nil && strings.Contains(request.URL.Path, "/versions") {
			w.versions.ServeHTTP(response, request)
			return
		}
		_, _ = io.WriteString(response, w.secrets)
	}))
	t.Cleanup(server.Close)
	w.app = &commands.App{
		Stdin:    strings.NewReader(""),
		Stdout:   &w.stdout,
		Stderr:   &w.stderr,
		Environ:  []string{"PATH=/bin", "KUBECONFIG=/other"},
		Lookup:   func(name string) (string, bool) { value, ok := w.variables[name]; return value, ok },
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		Runner:   w.runner,
		Dir:      filepath.Join(root, "infra"),
		Home:     w.home,
		Scaleway: []scw.ClientOption{scw.WithAPIURL(server.URL)},
	}
	return w
}

func write(t *testing.T, path, contents string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o644))
}

// potj runs a command line. No secret may ever be shown, or be an argument.
func (w *world) potj(t *testing.T, args ...string) error {
	t.Helper()
	err := w.app.Command().Run(t.Context(), append([]string{"potj"}, args...))
	shown := w.stdout.String() + w.stderr.String() + strings.Join(w.runner.Lines(), "\n")
	if err != nil {
		shown += err.Error()
	}
	for _, value := range []string{secretKey, passphrase, llmKey, newSecret} {
		require.NotContains(t, shown, value)
	}
	return err
}

const (
	kubectl = "kubectl --context admin@potj-staging --namespace potj "
	helm    = "helm --kube-context admin@potj-staging --namespace potj "
)

func deployment(name, tag string) string {
	return `{"metadata": {"name": "` + name + `"}, "spec": {"replicas": 1, "template": {"spec": {"containers": [{"image": "ghcr.io/x/y:` + tag + `"}]}}}, "status": {"updatedReplicas": 1, "availableReplicas": 1}}`
}

func running(webTag, releaseStatus string) map[string]runtest.Reply {
	return map[string]runtest.Reply{
		kubectl + "get deployments": {Stdout: `{"items": [` + deployment("potj-web", webTag) + `,` + deployment("potj-mcp", "1.8.1") + `,` + deployment("other", "7") + `]}`},
		helm + "list":               {Stdout: `[{"name": "potj", "revision": "42", "updated": "2026-12-31 09:22:36.210772385 +0000 UTC", "status": "` + releaseStatus + `"}]`},
	}
}

func TestEnvironmentIsRequired(t *testing.T) {
	for _, command := range []string{"doctor", "exec", "kubeconfig", "status", "verify", "logs"} {
		w := newWorld(t, nil)
		require.ErrorContains(t, w.potj(t, command), `Required flag "env" not set`, command)
		require.ErrorContains(t, w.potj(t, command, "--env", "local"), "unknown environment", command)
		require.Empty(t, w.runner.Commands, command)
	}
}

func TestStatus(t *testing.T) {
	w := newWorld(t, running("0.19.0", "deployed"))
	require.NoError(t, w.potj(t, "status", "--env", "staging"))
	out := w.stdout.String()
	require.Regexp(t, `potj-web +0\.19\.0 +1/1`, out)
	require.Regexp(t, `potj +42 +deployed +2026-12-31 09:22:36\n`, out)
	require.NotContains(t, out, "!")
}

func TestStatusShowsProblems(t *testing.T) {
	w := newWorld(t, running("0.18.0", "pending-upgrade"))
	// status only shows; verify is for checking.
	require.NoError(t, w.potj(t, "status", "--env", "staging"))
	require.Contains(t, w.stdout.String(), "! infra/versions.yaml here has 0.19.0")
	require.Contains(t, w.stdout.String(), "! not deployed")
}

func TestVerify(t *testing.T) {
	for name, test := range map[string]struct {
		tag   string
		smoke error
		want  string
	}{
		"good":          {"0.19.0", nil, ""},
		"wrong version": {"0.18.0", nil, "staging is not as expected"},
		"smoke fails":   {"0.19.0", &run.Error{Name: "smoke.sh", Code: 1}, "staging is not as expected"},
		"smoke missing": {"0.19.0", errors.New("no such file"), "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, running(test.tag, "deployed"))
			smoke := filepath.Join(filepath.Dir(w.app.Dir), "scripts", "smoke.sh")
			w.runner.Replies[smoke] = runtest.Reply{Err: test.smoke}
			err := w.potj(t, "verify", "--env", "staging")
			if test.want == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, test.want)
			}
			last := w.runner.Commands[len(w.runner.Commands)-1]
			require.Equal(t, []string{"staging.example"}, last.Args)
			require.Contains(t, last.Env, "SMOKE_TIMEOUT=30")
		})
	}
}

func TestLogs(t *testing.T) {
	w := newWorld(t, map[string]runtest.Reply{kubectl + "logs job/potj-setup": {Stdout: "Hub den-haag made\nleiden\nschema org_den_haag"}})
	require.NoError(t, w.potj(t, "logs", "setup", "--municipality", "den-haag", "--env", "staging"))
	require.Equal(t, "Hub den-haag made\nschema org_den_haag\n", w.stdout.String())

	w.stdout.Reset()
	require.NoError(t, w.potj(t, "logs", "--env", "staging", "--follow", "setup"))
	require.Contains(t, w.stdout.String(), "leiden")
	require.Equal(t, kubectl+"logs job/potj-setup --follow", w.runner.Lines()[1])

	require.NoError(t, w.potj(t, "logs", "--env", "staging", "--municipality", "utrecht", "setup"))
	require.Contains(t, w.stderr.String(), "No line in the log of potj-setup names utrecht")

	require.ErrorContains(t, w.potj(t, "logs", "--env", "staging", "web"), "setup|idm-config|db-init")
}

func TestExec(t *testing.T) {
	var kubeconfig, path string
	w := newWorld(t, map[string]runtest.Reply{
		"kubectl --context admin@potj-staging config view": {Stdout: "only staging"},
		"tofu": {Err: &run.Error{Name: "tofu", Code: 2}, Do: func(c run.Command) {
			for _, variable := range c.Env {
				if value, ok := strings.CutPrefix(variable, "KUBECONFIG="); ok {
					require.Empty(t, path, "KUBECONFIG is set twice")
					path = value
				}
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			kubeconfig = string(data)
		}},
	})
	err := w.potj(t, "exec", "--env", "staging", "--", "tofu", "-chdir=x", "plan", "--env", "y")
	require.Equal(t, commands.ExitError(2), err)
	require.Equal(t, "only staging", kubeconfig)
	require.NoFileExists(t, path)
	last := w.runner.Commands[1]
	require.Equal(t, []string{"-chdir=x", "plan", "--env", "y"}, last.Args)
	require.Contains(t, last.Env, "AWS_SECRET_ACCESS_KEY="+secretKey)
	require.Contains(t, last.Env, "env=staging")
}

func TestExecShellWithoutCluster(t *testing.T) {
	w := newWorld(t, map[string]runtest.Reply{
		"kubectl": {Err: errors.New("no context")},
		"/bin/testsh": {Do: func(c run.Command) {
			path := strings.TrimPrefix(c.Env[len(c.Env)-1], "KUBECONFIG=")
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Empty(t, data, "kubectl must not reach another cluster")
		}},
	})
	require.NoError(t, w.potj(t, "exec", "--env", "production"))
	require.Contains(t, w.stderr.String(), "Run potj kubeconfig --env production")
	require.Contains(t, w.stderr.String(), "Shell for production")
}

func TestExecRefusesOtherKey(t *testing.T) {
	w := newWorld(t, nil)
	w.secrets = `{"secrets": [], "total_count": 0}`
	require.ErrorContains(t, w.potj(t, "exec", "--env", "production", "--", "tofu"), "is it the key of another environment?")
	require.Empty(t, w.runner.Commands)
}

func TestKubeconfig(t *testing.T) {
	w := newWorld(t, map[string]runtest.Reply{
		"tofu": {},
	})
	stage := filepath.Join(filepath.Dir(w.app.Dir), "infra", "envs", "staging", "platform")
	output := "tofu -chdir=" + stage + " output -raw -no-color kubeconfig_file"
	w.runner.Replies[output] = runtest.Reply{Stdout: "clusters: [{name: a, cluster: {server: x}}]\nusers: [{name: b, user: {token: t}}]\n"}
	require.NoError(t, w.potj(t, "kubeconfig", "--env", "staging"))
	require.Equal(t, []string{"tofu -chdir=" + stage + " init -input=false -no-color", output}, w.runner.Lines())
	data, err := os.ReadFile(filepath.Join(w.home, ".kube", "config"))
	require.NoError(t, err)
	require.Contains(t, string(data), "admin@potj-staging")
}

func TestDoctor(t *testing.T) {
	replies := map[string]runtest.Reply{
		kubectl + "get deployment potj-web": {Stdout: "deployment.apps/potj-web\n"},
		"git":                               {Stdout: "abc\trefs/heads/main\n"},
	}
	w := newWorld(t, replies)
	require.NoError(t, w.potj(t, "doctor", "--env", "staging"), w.stdout.String())
	require.Equal(t, 4, strings.Count(w.stdout.String(), "ok    "))

	// An outdated list is a warning.
	w = newWorld(t, map[string]runtest.Reply{
		kubectl + "get deployment potj-web": {Stdout: "deployment.apps/potj-web\n"},
		"git":                               {Stdout: "abc\n"},
		"git -C":                            {Stdout: "abc\n"},
	})
	w.runner.Replies["git -C "+filepath.Join(filepath.Dir(w.app.Dir), "municipalities")+" rev-parse"] = runtest.Reply{Stdout: "def\n"}
	require.NoError(t, w.potj(t, "doctor", "--env", "staging"))
	require.Contains(t, w.stdout.String(), "warn  municipality lists: municipalities/ is not at the latest main")

	// Every check runs, also after one that fails.
	w = newWorld(t, map[string]runtest.Reply{"git": replies["git"]})
	w.app.LookPath = func(name string) (string, error) {
		if name == "tofu" {
			return "", errors.New("not found")
		}
		return name, nil
	}
	delete(w.variables, "TF_VAR_state_passphrase")
	require.EqualError(t, w.potj(t, "doctor", "--env", "staging"), "3 check(s) failed")
	out := w.stdout.String()
	require.Contains(t, out, "not installed: tofu")
	require.Contains(t, out, "not set: TF_VAR_state_passphrase")
	require.Contains(t, out, "potj kubeconfig --env staging")
	require.Contains(t, out, "ok    municipality lists")
}
