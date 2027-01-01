// Package versions reads and changes infra/versions.yaml: the image tags of the
// applications, the same for staging and production.
package versions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"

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

// images are the images of a release, by the tag they have. All but gomcp's
// come from the same build.
var images = []struct {
	name string
	tag  func(*Versions) string
}{
	{"prompts-on-the-job/prompts-on-the-job/server", func(v *Versions) string { return v.Kikos }},
	{"prompts-on-the-job/prompts-on-the-job/assets", func(v *Versions) string { return v.Kikos }},
	{"prompts-on-the-job/prompts-on-the-job/embeddings", func(v *Versions) string { return v.Kikos }},
	{"prompts-on-the-job/potj-mcp", func(v *Versions) string { return v.MCP }},
}

// Registry looks images up, without signing in: they are public.
type Registry struct {
	Client *http.Client
	URL    string // https://ghcr.io
}

// Missing returns the images of these versions that are not published.
func (r *Registry) Missing(ctx context.Context, v *Versions) ([]string, error) {
	var missing []string
	for _, image := range images {
		tag := image.tag(v)
		found, err := r.exists(ctx, image.name, tag)
		if err != nil {
			return nil, err
		}
		if !found {
			missing = append(missing, image.name+":"+tag)
		}
	}
	return missing, nil
}

const manifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json"

func (r *Registry) exists(ctx context.Context, name, tag string) (bool, error) {
	// A public image needs a token too, which anyone gets.
	response, err := r.do(ctx, http.MethodGet, "/token?scope=repository:"+name+":pull", "")
	if err != nil {
		return false, err
	}
	defer func() { _ = response.Body.Close() }()
	var answer struct {
		Token string `json:"token"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&answer) != nil {
		return false, fmt.Errorf("can't look up %s: %s", name, response.Status)
	}
	manifest, err := r.do(ctx, http.MethodHead, "/v2/"+name+"/manifests/"+tag, answer.Token)
	if err != nil {
		return false, err
	}
	_ = manifest.Body.Close()
	switch manifest.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, fmt.Errorf("can't look up %s:%s: %s", name, tag, manifest.Status)
}

func (r *Registry) do(ctx context.Context, method, path, token string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, r.URL+path, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Accept", manifestTypes)
	}
	return r.Client.Do(request)
}

var tagPattern = regexp.MustCompile(`^[0-9A-Za-z_][0-9A-Za-z_.-]{0,127}$`)

// CheckTag returns an error if tag can't be the tag of an image.
func CheckTag(tag string) error {
	if !tagPattern.MatchString(tag) {
		return fmt.Errorf("%q is not an image tag", tag)
	}
	return nil
}

// Write changes the versions of the checkout in root. Only the tags in the
// file change: its comments stay.
func (v *Versions) Write(root string) error {
	data, err := os.ReadFile(Path(root))
	if err != nil {
		return err
	}
	for name, tag := range map[string]string{"kikos_image_tag": v.Kikos, "mcp_image_tag": v.MCP} {
		if err := CheckTag(tag); err != nil {
			return err
		}
		pattern := regexp.MustCompile(`(?m)^(` + name + `:[ \t]*")[^"\n]*(")`)
		if len(pattern.FindAll(data, -1)) != 1 {
			return fmt.Errorf("%s: expected one line %s: \"…\"", Path(root), name)
		}
		data = pattern.ReplaceAll(data, []byte("${1}"+tag+"${2}"))
	}
	return os.WriteFile(Path(root), data, 0o644)
}
