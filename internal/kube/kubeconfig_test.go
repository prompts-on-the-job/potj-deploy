package kube_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
	"promptsonthejob.nl/deploy/internal/kube"
)

const added = `apiVersion: v1
kind: Config
current-context: admin@k8s
clusters:
  - name: k8s
    cluster: {server: "https://new.example", certificate-authority-data: bmV3}
contexts:
  - name: admin@k8s
    context: {cluster: k8s, user: admin}
users:
  - name: admin
    user: {token: new-token}
`

// As kubectl writes it, with an outdated entry of staging.
const existing = `apiVersion: v1
clusters:
- cluster:
    server: https://other.example
    certificate-authority: relative/ca.crt
  name: other
- cluster:
    insecure-skip-tls-verify: true
    server: https://old.example
  name: potj-staging
contexts:
- context:
    cluster: other
    user: other
  name: other
- context:
    cluster: potj-staging
    namespace: old
    user: potj-staging-admin
  name: admin@potj-staging
current-context: other
kind: Config
users:
- name: other
  user:
    exec: {command: login, args: [a, b]}
- name: potj-staging-admin
  user:
    client-key-data: b2xk
`

func parse(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var config map[string]any
	require.NoError(t, yaml.Unmarshal(data, &config))
	return config
}

func TestUpsertReplaces(t *testing.T) {
	out, err := kube.Upsert([]byte(existing), []byte(added), "staging", "admin@potj-staging")
	require.NoError(t, err)
	before, after := parse(t, []byte(existing)), parse(t, out)

	require.Equal(t, "other", after["current-context"])
	for _, list := range []string{"clusters", "contexts", "users"} {
		require.Len(t, after[list], 2)
		require.Equal(t, before[list].([]any)[0], after[list].([]any)[0], "the other entry of %s changed", list)
	}
	// Nothing of the old entry is left.
	require.Equal(t, map[string]any{
		"name":    "potj-staging",
		"cluster": map[string]any{"server": "https://new.example", "certificate-authority-data": "bmV3"},
	}, after["clusters"].([]any)[1])
	require.Equal(t, map[string]any{
		"name": "potj-staging-admin", "user": map[string]any{"token": "new-token"},
	}, after["users"].([]any)[1])
	require.Equal(t, map[string]any{
		"name":    "admin@potj-staging",
		"context": map[string]any{"cluster": "potj-staging", "user": "potj-staging-admin"},
	}, after["contexts"].([]any)[1])

	again, err := kube.Upsert(out, []byte(added), "staging", "admin@potj-staging")
	require.NoError(t, err)
	require.Equal(t, string(out), string(again))
}

func TestUpsertAdds(t *testing.T) {
	for name, existing := range map[string]string{
		"no file":     "",
		"empty lists": "apiVersion: v1\nkind: Config\nclusters: []\ncontexts: null\nusers: []\ncurrent-context: \"\"\n",
		"other entry": "clusters: [{name: a, cluster: {server: x}}]\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := kube.Upsert([]byte(existing), []byte(added), "production", "admin@potj-production")
			require.NoError(t, err)
			config := parse(t, out)
			require.Contains(t, config["contexts"], map[string]any{
				"name":    "admin@potj-production",
				"context": map[string]any{"cluster": "potj-production", "user": "potj-production-admin"},
			})
			require.Empty(t, config["current-context"], "a new context must not become the current one")
		})
	}
}

func TestUpsertRefuses(t *testing.T) {
	for name, test := range map[string]struct{ existing, added, want string }{
		"broken file":  {"a: [secret", added, "the existing kubeconfig is not valid YAML"},
		"not a config": {"- secret", added, "the existing kubeconfig is not valid YAML"},
		"wrong list":   {"clusters: secret", added, "clusters in the existing kubeconfig is not a list"},
		"nothing new":  {existing, "", "expected one cluster and one user in the new kubeconfig, found 0 and 0"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := kube.Upsert([]byte(test.existing), []byte(test.added), "staging", "admin@potj-staging")
			require.EqualError(t, err, test.want)
		})
	}
}

func TestUpsertFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	require.NoError(t, os.WriteFile(target, []byte(existing), 0o644))
	link := filepath.Join(dir, "config")
	require.NoError(t, os.Symlink(target, link))

	require.NoError(t, kube.UpsertFile(link, []byte(added), "staging", "admin@potj-staging"))
	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the link was replaced")
	info, err = os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	written, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Contains(t, string(written), "new-token")

	// A failure leaves the file alone, and no temporary file.
	require.Error(t, kube.UpsertFile(link, nil, "staging", "admin@potj-staging"))
	same, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, written, same)
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, files, 2)
}

func TestUpsertFileNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".kube", "config")
	require.NoError(t, kube.UpsertFile(path, []byte(added), "staging", "admin@potj-staging"))
	require.FileExists(t, path)
}
