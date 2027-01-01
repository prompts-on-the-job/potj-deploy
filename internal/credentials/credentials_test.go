package credentials_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/credentials"
	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/run/runtest"
)

var staging = &environment.Environment{Name: "staging", ProjectID: "project"}

const item = `{"fields": [
	{"label": "access-key", "value": "op-access"},
	{"label": "secret-key", "value": "op-secret"},
	{"label": "state-passphrase", "value": "op-state"},
	{"label": "llm-api-key", "value": "op-llm"},
	{"label": "organization-id", "value": "op-organization"}]}`

func lookup(variables map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := variables[name]
		return value, ok
	}
}

func TestLoadVariables(t *testing.T) {
	c, err := credentials.Load(t.Context(), staging, lookup(map[string]string{
		"POTJ_ENV": "staging", "SCW_ACCESS_KEY": "access", "SCW_SECRET_KEY": "secret",
	}), &runtest.Runner{})
	require.NoError(t, err)
	require.Equal(t, "access", c.AccessKey.Expose())
	require.Equal(t, "environment variables", c.Source)

	// Without the rest it can talk to Scaleway, but not run OpenTofu.
	_, err = c.Environ(nil, staging, "/home")
	require.EqualError(t, err, "not set: SCW_DEFAULT_ORGANIZATION_ID, TF_VAR_llm_api_key, TF_VAR_state_passphrase")
}

func TestLoadVariablesOfOtherEnvironment(t *testing.T) {
	_, err := credentials.Load(t.Context(), staging, lookup(map[string]string{
		"POTJ_ENV": "production", "SCW_ACCESS_KEY": "access", "SCW_SECRET_KEY": "secret",
	}), &runtest.Runner{})
	require.ErrorContains(t, err, "POTJ_ENV=production, not staging")
}

func TestLoadHalfAKey(t *testing.T) {
	_, err := credentials.Load(t.Context(), staging, lookup(map[string]string{"SCW_SECRET_KEY": "s3cret"}), &runtest.Runner{})
	require.ErrorContains(t, err, "set both")
	require.NotContains(t, err.Error(), "s3cret")
}

func TestLoadOnePassword(t *testing.T) {
	runner := &runtest.Runner{Replies: map[string]runtest.Reply{"op item get": {Stdout: item}}}
	// The .envrc sets these two also without an environment: they don't count.
	c, err := credentials.Load(t.Context(), staging, lookup(map[string]string{
		"TF_VAR_llm_api_key": "variable", "SCW_DEFAULT_ORGANIZATION_ID": "variable", "POTJ_OP_VAULT": "Team",
	}), runner)
	require.NoError(t, err)
	require.Equal(t, []string{"op item get 'potj-deploy staging' --format json --vault Team"}, runner.Lines())
	require.Equal(t, "op-llm", c.LLMAPIKey.Expose())
	require.Equal(t, "op-organization", c.OrganizationID.Expose())
}

func TestLoadOnePasswordFails(t *testing.T) {
	for name, test := range map[string]struct {
		reply runtest.Reply
		want  string
	}{
		"missing fields": {runtest.Reply{Stdout: `{"fields": [{"label": "secret-key", "value": "op-secret"}]}`},
			`the 1Password item "potj-deploy staging" has no access-key, state-passphrase, llm-api-key, organization-id`},
		"no JSON":   {runtest.Reply{Stdout: "op-secret"}, `unexpected answer from 1Password for "potj-deploy staging"`},
		"no access": {runtest.Reply{Err: errors.New("not signed in")}, `can't read "potj-deploy staging" from 1Password: not signed in`},
	} {
		t.Run(name, func(t *testing.T) {
			runner := &runtest.Runner{Replies: map[string]runtest.Reply{"op": test.reply}}
			_, err := credentials.Load(t.Context(), staging, lookup(nil), runner)
			require.EqualError(t, err, test.want)
		})
	}
}

func TestEnviron(t *testing.T) {
	runner := &runtest.Runner{Replies: map[string]runtest.Reply{"op": {Stdout: item}}}
	c, err := credentials.Load(t.Context(), staging, lookup(nil), runner)
	require.NoError(t, err)
	environ, err := c.Environ([]string{"PATH=/bin", "SCW_DEFAULT_REGION=fr-par", "AWS_PROFILE=other", "env=production"}, staging, "/home")
	require.NoError(t, err)
	require.Equal(t, []string{
		"PATH=/bin",
		"SCW_ACCESS_KEY=op-access",
		"SCW_SECRET_KEY=op-secret",
		"SCW_DEFAULT_ORGANIZATION_ID=op-organization",
		"SCW_CONFIG_PATH=/home/.config/scw/none.yaml",
		"AWS_ACCESS_KEY_ID=op-access",
		"AWS_SECRET_ACCESS_KEY=op-secret",
		`GRAFANA_HTTP_HEADERS={"X-Auth-Token":"op-secret"}`,
		"TF_VAR_state_passphrase=op-state",
		"TF_VAR_llm_api_key=op-llm",
		"POTJ_ENV=staging",
		"env=staging",
		"project_id=project",
	}, environ)
}
