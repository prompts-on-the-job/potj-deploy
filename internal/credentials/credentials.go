// Package credentials gets the keys of an environment, from variables that are
// already set or from 1Password.
package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/run"
	"promptsonthejob.nl/deploy/internal/secret"
)

// Credentials are the keys of one environment.
type Credentials struct {
	AccessKey       secret.String
	SecretKey       secret.String
	StatePassphrase secret.String
	LLMAPIKey       secret.String
	OrganizationID  secret.String
	Source          string // where they come from, to show
}

// Load returns the credentials of an environment. If a Scaleway key is set in
// a variable, all of them come from variables, otherwise all from 1Password.
// Mixing the two could combine the keys of two environments.
func Load(ctx context.Context, env *environment.Environment, lookup func(string) (string, bool), runner run.Runner) (*Credentials, error) {
	get := func(name string) secret.String {
		value, _ := lookup(name)
		return secret.New(value)
	}
	c := &Credentials{
		AccessKey:       get("SCW_ACCESS_KEY"),
		SecretKey:       get("SCW_SECRET_KEY"),
		StatePassphrase: get("TF_VAR_state_passphrase"),
		LLMAPIKey:       get("TF_VAR_llm_api_key"),
		OrganizationID:  get("SCW_DEFAULT_ORGANIZATION_ID"),
		Source:          "environment variables",
	}
	if c.AccessKey.IsEmpty() && c.SecretKey.IsEmpty() {
		vault, _ := lookup("POTJ_OP_VAULT")
		return fromOnePassword(ctx, env, vault, runner)
	}
	if set, _ := lookup("POTJ_ENV"); set != "" && set != env.Name {
		return nil, fmt.Errorf("the variables are for POTJ_ENV=%s, not %s: unset SCW_ACCESS_KEY and SCW_SECRET_KEY to use 1Password", set, env.Name)
	}
	if c.AccessKey.IsEmpty() || c.SecretKey.IsEmpty() {
		return nil, errors.New("set both SCW_ACCESS_KEY and SCW_SECRET_KEY, or neither to use 1Password")
	}
	return c, nil
}

func fromOnePassword(ctx context.Context, env *environment.Environment, vault string, runner run.Runner) (*Credentials, error) {
	item := "potj-deploy " + env.Name
	args := []string{"item", "get", item, "--format", "json"}
	if vault != "" {
		args = append(args, "--vault", vault)
	}
	out, err := run.Output(ctx, runner, run.Command{Name: "op", Args: args})
	if err != nil {
		return nil, fmt.Errorf("can't read %q from 1Password: %w", item, err)
	}
	var found struct {
		Fields []struct {
			Label string `json:"label"`
			Value string `json:"value"`
		} `json:"fields"`
	}
	// The JSON error could quote the item, so leave it out.
	if json.Unmarshal(out, &found) != nil {
		return nil, fmt.Errorf("unexpected answer from 1Password for %q", item)
	}
	c := &Credentials{Source: fmt.Sprintf("1Password (%s)", item)}
	fields := []struct {
		label string
		value *secret.String
	}{
		{"access-key", &c.AccessKey},
		{"secret-key", &c.SecretKey},
		{"state-passphrase", &c.StatePassphrase},
		{"llm-api-key", &c.LLMAPIKey},
		{"organization-id", &c.OrganizationID},
	}
	var missing []string
	for _, field := range fields {
		for _, f := range found.Fields {
			if f.Label == field.label {
				*field.value = secret.New(f.Value)
			}
		}
		if field.value.IsEmpty() {
			missing = append(missing, field.label)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the 1Password item %q has no %s", item, strings.Join(missing, ", "))
	}
	return c, nil
}

// replaced are the variables Environ sets or leaves out on purpose. Region and
// zone only come from the provider blocks (docs/runbooks/setup.md step 3).
var replaced = []string{
	"SCW_ACCESS_KEY", "SCW_SECRET_KEY", "SCW_DEFAULT_ORGANIZATION_ID",
	"SCW_DEFAULT_PROJECT_ID", "SCW_DEFAULT_REGION", "SCW_DEFAULT_ZONE",
	"SCW_PROFILE", "SCW_CONFIG_PATH",
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE",
	"GRAFANA_HTTP_HEADERS", "TF_VAR_state_passphrase", "TF_VAR_llm_api_key",
	"POTJ_ENV", "env", "project_id",
}

// Environ returns base with the variables that OpenTofu, scw and the scripts
// in this repository need.
func (c *Credentials) Environ(base []string, env *environment.Environment, home string) ([]string, error) {
	var missing []string
	for name, value := range map[string]secret.String{
		"SCW_DEFAULT_ORGANIZATION_ID": c.OrganizationID,
		"TF_VAR_state_passphrase":     c.StatePassphrase,
		"TF_VAR_llm_api_key":          c.LLMAPIKey,
	} {
		if value.IsEmpty() {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("not set: %s", strings.Join(missing, ", "))
	}
	headers, err := json.Marshal(map[string]string{"X-Auth-Token": c.SecretKey.Expose()})
	if err != nil {
		return nil, err
	}
	environ := Without(base, replaced...)
	return append(environ,
		"SCW_ACCESS_KEY="+c.AccessKey.Expose(),
		"SCW_SECRET_KEY="+c.SecretKey.Expose(),
		"SCW_DEFAULT_ORGANIZATION_ID="+c.OrganizationID.Expose(),
		// A file that does not exist: no profile, so no second source.
		"SCW_CONFIG_PATH="+filepath.Join(home, ".config", "scw", "none.yaml"),
		"AWS_ACCESS_KEY_ID="+c.AccessKey.Expose(),
		"AWS_SECRET_ACCESS_KEY="+c.SecretKey.Expose(),
		"GRAFANA_HTTP_HEADERS="+string(headers),
		"TF_VAR_state_passphrase="+c.StatePassphrase.Expose(),
		"TF_VAR_llm_api_key="+c.LLMAPIKey.Expose(),
		"POTJ_ENV="+env.Name,
		"env="+env.Name,
		"project_id="+env.ProjectID,
	), nil
}

// Without returns environ without the named variables.
func Without(environ []string, names ...string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(names, name)
	})
}
