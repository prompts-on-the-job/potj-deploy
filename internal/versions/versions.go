// Package versions reads infra/versions.yaml: the image tags of the
// applications, the same for staging and production.
package versions

import (
	"fmt"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"
)

// Versions are the image tags.
type Versions struct {
	Kikos string `yaml:"kikos_image_tag"` // server, assets and embeddings
	MCP   string `yaml:"mcp_image_tag"`   // gomcp
}

// Path is the file with the versions in the checkout root.
func Path(root string) string {
	return filepath.Join(root, "infra", "versions.yaml")
}

// Read returns the versions of the checkout in root.
func Read(root string) (*Versions, error) {
	data, err := os.ReadFile(Path(root))
	if err != nil {
		return nil, err
	}
	var v Versions
	if err := yaml.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", Path(root), err)
	}
	if v.Kikos == "" || v.MCP == "" {
		return nil, fmt.Errorf("%s: kikos_image_tag or mcp_image_tag is missing", Path(root))
	}
	return &v, nil
}

// Of returns the tag a Deployment of the applications should run, and false
// for one that has its version elsewhere.
func (v *Versions) Of(deployment string) (string, bool) {
	switch deployment {
	case "potj-web", "potj-assets", "potj-embeddings":
		return v.Kikos, true
	case "potj-mcp":
		return v.MCP, true
	}
	return "", false
}
