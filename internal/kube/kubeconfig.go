package kube

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"
)

// Upsert adds the cluster and user of a kubeconfig file (added) to another one
// (existing, may be empty) as the context name, or replaces them there. Other
// entries and the current context stay as they are.
func Upsert(existing, added []byte, environment, name string) ([]byte, error) {
	cluster, user, err := entries(added)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(existing)) == 0 {
		existing = []byte("apiVersion: v1\nkind: Config\n")
	}
	var document yaml.Node
	// The errors of this package can quote a line, which may hold a key.
	if yaml.Unmarshal(existing, &document) != nil || len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the existing kubeconfig is not valid YAML")
	}
	config := document.Content[0]
	clusterName, userName := "potj-"+environment, "potj-"+environment+"-admin"
	context := mapping("cluster", scalar(clusterName), "user", scalar(userName))
	for _, entry := range []struct {
		list, key, name string
		value           *yaml.Node
	}{
		{"clusters", "cluster", clusterName, cluster},
		{"users", "user", userName, user},
		{"contexts", "context", name, context},
	} {
		if err := upsertNamed(config, entry.list, entry.key, entry.name, entry.value); err != nil {
			return nil, err
		}
	}
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return nil, err
	}
	return out.Bytes(), encoder.Close()
}

// entries returns the only cluster and the only user of a kubeconfig file.
func entries(data []byte) (cluster, user *yaml.Node, err error) {
	var config struct {
		Clusters []struct {
			Cluster yaml.Node `yaml:"cluster"`
		} `yaml:"clusters"`
		Users []struct {
			User yaml.Node `yaml:"user"`
		} `yaml:"users"`
	}
	if yaml.Unmarshal(data, &config) != nil {
		return nil, nil, errors.New("the new kubeconfig is not valid YAML")
	}
	if len(config.Clusters) != 1 || len(config.Users) != 1 {
		return nil, nil, fmt.Errorf("expected one cluster and one user in the new kubeconfig, found %d and %d",
			len(config.Clusters), len(config.Users))
	}
	return &config.Clusters[0].Cluster, &config.Users[0].User, nil
}

func scalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

// mapping makes a mapping of two keys.
func mapping(key1 string, value1 *yaml.Node, key2 string, value2 *yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{scalar(key1), value1, scalar(key2), value2}}
}

func lookup(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func upsertNamed(config *yaml.Node, list, key, name string, value *yaml.Node) error {
	entry := mapping("name", scalar(name), key, value)
	items := lookup(config, list)
	if items == nil {
		items = &yaml.Node{}
		config.Content = append(config.Content, scalar(list), items)
	}
	if items.Kind != yaml.SequenceNode {
		if items.Kind != 0 && items.Tag != "!!null" {
			return fmt.Errorf("%s in the existing kubeconfig is not a list", list)
		}
		*items = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	}
	items.Style = 0 // "[]" becomes a list with a line per item
	for i, item := range items.Content {
		if found := lookup(item, "name"); found != nil && found.Value == name {
			items.Content[i] = entry
			return nil
		}
	}
	items.Content = append(items.Content, entry)
	return nil
}

// UpsertFile does Upsert on a file, in one step: it has the old or the new
// contents, never half of them.
func UpsertFile(path string, added []byte, environment, name string) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	data, err := Upsert(existing, added, environment, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// CreateTemp makes the file with mode 0600.
	temporary, err := os.CreateTemp(filepath.Dir(path), ".potj-kubeconfig-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	_, err = temporary.Write(data)
	if err := errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
