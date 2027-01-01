// Package environment knows staging and production: the facts the CLI needs
// about them come from the OpenTofu settings in this repository.
package environment

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

// Names are the environments the CLI can work on.
var Names = []string{"staging", "production"}

// Namespace is where the applications run, in every environment.
const Namespace = "potj"

// Environment is one installation on Scaleway.
type Environment struct {
	Name      string
	ProjectID string // of Scaleway
	Domain    string // for example promptsonthejob.dev
	Root      string // the potj-deploy checkout
}

var (
	projectID = regexp.MustCompile(`(?m)^project_id\s*=\s*"([^"]+)"`)
	dnsZone   = regexp.MustCompile(`(?m)^\s*dns_zone\s*=\s*"([^"]+)"`)
)

// CheckName returns an error if name is not an environment.
func CheckName(name string) error {
	if !slices.Contains(Names, name) {
		return fmt.Errorf("unknown environment %q: use staging or production", name)
	}
	return nil
}

// Load reads the facts of an environment from the checkout in root.
func Load(root, name string) (*Environment, error) {
	if err := CheckName(name); err != nil {
		return nil, err
	}
	e := &Environment{Name: name, Root: root}
	path := filepath.Join(e.StageDir("platform"), "terraform.tfvars")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for _, setting := range []struct {
		name    string
		pattern *regexp.Regexp
		value   *string
	}{
		{"project_id", projectID, &e.ProjectID},
		{"dns_zone", dnsZone, &e.Domain},
	} {
		match := setting.pattern.FindSubmatch(data)
		if match == nil {
			return nil, fmt.Errorf("no %s in %s", setting.name, path)
		}
		*setting.value = string(match[1])
	}
	return e, nil
}

// Context is the name of the kubectl context.
func (e *Environment) Context() string {
	return "admin@potj-" + e.Name
}

// StageDir is the directory of an OpenTofu stage: platform, addons or apps.
func (e *Environment) StageDir(stage string) string {
	return filepath.Join(e.Root, "infra", "envs", e.Name, stage)
}

// MunicipalitiesDir is the checkout of the private repository.
func (e *Environment) MunicipalitiesDir() string {
	return filepath.Join(e.Root, "municipalities")
}

// MunicipalitiesFile is the list of this environment.
func (e *Environment) MunicipalitiesFile() string {
	return filepath.Join(e.MunicipalitiesDir(), e.Name, "municipalities.yaml")
}

// FindRoot returns the potj-deploy checkout that holds dir.
func FindRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "infra", "versions.yaml")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("not in a checkout of potj-deploy: run potj from there")
		}
		dir = parent
	}
}
