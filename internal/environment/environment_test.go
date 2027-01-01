package environment_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/environment"
)

func TestLoad(t *testing.T) {
	// The real settings of this repository.
	root, err := environment.FindRoot(".")
	require.NoError(t, err)
	for name, domain := range map[string]string{
		"staging":    "promptsonthejob.dev",
		"production": "promptsonthejob.nl",
	} {
		e, err := environment.Load(root, name)
		require.NoError(t, err)
		require.Equal(t, domain, e.Domain)
		require.Regexp(t, `^[0-9a-f-]{36}$`, e.ProjectID)
		require.Equal(t, "admin@potj-"+name, e.Context())
	}
}

func TestLoadUnknown(t *testing.T) {
	_, err := environment.Load(t.TempDir(), "local")
	require.ErrorContains(t, err, `unknown environment "local"`)
}

func TestLoadMissingSetting(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "infra", "envs", "staging", "platform")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "terraform.tfvars"), []byte("project_id = \"x\"\n"), 0o644))
	_, err := environment.Load(root, "staging")
	require.ErrorContains(t, err, "no dns_zone in")
}

func TestFindRootOutside(t *testing.T) {
	_, err := environment.FindRoot(t.TempDir())
	require.ErrorContains(t, err, "not in a checkout of potj-deploy")
}
