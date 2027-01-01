package commands_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/run"
	"promptsonthejob.nl/deploy/internal/run/runtest"
)

// registry has the images server, assets and embeddings 0.20.0 and potj-mcp
// 1.8.1; 0.21.0 has no embeddings.
func registry(t *testing.T, w *world) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/token" {
			_, _ = fmt.Fprintf(response, `{"token": "for %s"}`, request.URL.Query().Get("scope"))
			return
		}
		name, tag, _ := strings.Cut(strings.TrimPrefix(request.URL.Path, "/v2/prompts-on-the-job/"), "/manifests/")
		if request.Header.Get("Authorization") != "Bearer for repository:prompts-on-the-job/"+name+":pull" {
			response.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case name == "potj-mcp" && tag == "1.8.1", name != "potj-mcp" && tag == "0.20.0",
			tag == "0.21.0" && !strings.HasSuffix(name, "embeddings"):
		case tag == "0.22.0":
			response.WriteHeader(http.StatusTooManyRequests)
		default:
			response.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	w.app.HTTP, w.app.Registry = server.Client(), server.URL
}

func TestVersionsSet(t *testing.T) {
	w := newWorld(t, nil)
	registry(t, w)
	path := filepath.Join(w.app.Dir, "versions.yaml")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	for want, args := range map[string][]string{
		"name a version":        nil,
		"is not an image tag":   {"--kikos", "1.0 beta"},
		"429 Too Many Requests": {"--kikos", "0.22.0"},
		"not on ghcr.io, so nothing was changed: prompts-on-the-job/prompts-on-the-job/embeddings:0.21.0": {"--kikos", "0.21.0"},
	} {
		require.ErrorContains(t, w.potj(t, append([]string{"versions", "set"}, args...)...), want)
		same, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, string(before), string(same))
	}

	w.stdout.Reset()
	require.NoError(t, w.potj(t, "versions", "set", "--kikos", "v0.20.0"))
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, strings.Replace(string(before), "0.19.0", "0.20.0", 1), string(after))
	require.Contains(t, w.stdout.String(), "prompts-on-the-job: 0.19.0 → 0.20.0\n  https://github.com/prompts-on-the-job/prompts-on-the-job/compare/v0.19.0...v0.20.0\n")

	require.NoError(t, w.potj(t, "versions", "set", "--kikos", "0.20.0", "--mcp", "1.8.1"))
	same, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(after), string(same))
}

func embeddingsWorld(t *testing.T, log, condition string) *world {
	t.Helper()
	tries := 0
	w := newWorld(t, map[string]runtest.Reply{
		kubectl + "create job embeddings-potj-": {},
		kubectl + "delete job embeddings-potj-": {},
		kubectl + "get job embeddings-potj-":    {Stdout: `{"status": {"active": 1}}`},
	})
	w.runner.Replies[kubectl+"logs job/embeddings-potj-"] = runtest.Reply{Err: errors.New("ContainerCreating"), Do: func(run.Command) {
		if tries++; tries == 2 { // the pod runs, and ends
			w.runner.Replies[kubectl+"logs job/embeddings-potj-"] = runtest.Reply{Stdout: log}
			w.runner.Replies[kubectl+"get job embeddings-potj-"] = runtest.Reply{Stdout: job(condition)}
		}
	}}
	return w
}

func TestEmbeddingsRun(t *testing.T) {
	for log, want := range map[string]string{
		"default: 0 prompt(s) updated.\norg_a: 0 prompt(s) updated.\n":   "Nothing left to do",
		"default: 12 prompt(s) updated.\norg_a: 30 prompt(s) updated.\n": "42 prompt(s) updated. Run this again",
	} {
		w := embeddingsWorld(t, log, "Complete")
		require.NoError(t, w.potj(t, "embeddings", "run", "--env", "staging"))
		require.Contains(t, w.stdout.String(), want)
		require.Contains(t, w.runner.Lines()[0], "--from=cronjob/potj-update-embeddings")
		require.Len(t, w.changes(), 2, "the Job is made and deleted")
	}
}

func TestEmbeddingsRunFails(t *testing.T) {
	w := embeddingsWorld(t, "broken\n", "Failed")
	require.ErrorContains(t, w.potj(t, "embeddings", "run", "--env", "staging"), "failed; it is kept")
	require.Len(t, w.changes(), 1)

	w = newWorld(t, nil)
	require.ErrorContains(t, w.potj(t, "embeddings", "run", "--env", "production"), "use --yes")
	require.Empty(t, w.runner.Commands)
}

func TestEmbeddingsModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(response, `{"model": "clips/e5-small-trm-nl", "data": [{"embedding": [0.1, 0.2, 0.3]}]}`)
	}))
	defer server.Close()
	w := newWorld(t, map[string]runtest.Reply{kubectl + "port-forward service/potj-embeddings :8080": {
		Stdout: "Forwarding from " + strings.TrimPrefix(server.URL, "http://") + " -> 8080\n",
	}})
	w.app.HTTP = server.Client()
	require.NoError(t, w.potj(t, "embeddings", "model", "--env", "staging"))
	require.Equal(t, "clips/e5-small-trm-nl, 3 dimensions\n", w.stdout.String())

	w.runner.Replies = map[string]runtest.Reply{kubectl + "port-forward": {Err: errors.New("no pod")}}
	require.EqualError(t, w.potj(t, "embeddings", "model", "--env", "staging"), "can't reach the embeddings server: no pod")
}
