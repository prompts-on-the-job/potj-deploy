// Package kube talks to the cluster of an environment, through kubectl and
// helm. Every command names the context: the current one is never used.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/run"
)

// Cluster is the cluster of one environment.
type Cluster struct {
	Runner  run.Runner
	Context string
}

// New returns the cluster of an environment.
func New(runner run.Runner, env *environment.Environment) *Cluster {
	return &Cluster{Runner: runner, Context: env.Context()}
}

// Kubectl makes a kubectl command in the namespace of the applications.
func (c *Cluster) Kubectl(args ...string) run.Command {
	return run.Command{Name: "kubectl", Args: append([]string{"--context", c.Context, "--namespace", environment.Namespace}, args...)}
}

// Helm makes a helm command in the namespace of the applications.
func (c *Cluster) Helm(args ...string) run.Command {
	return run.Command{Name: "helm", Args: append([]string{"--kube-context", c.Context, "--namespace", environment.Namespace}, args...)}
}

// Config returns a kubeconfig file with only this context, selected.
func (c *Cluster) Config(ctx context.Context) ([]byte, error) {
	return run.Output(ctx, c.Runner, run.Command{Name: "kubectl", Args: []string{
		"--context", c.Context, "config", "view", "--raw", "--minify", "--flatten",
	}})
}

// Deployment is what the CLI shows of a Deployment.
type Deployment struct {
	Name    string
	Image   string // of the first container
	Ready   int    // updated and available pods
	Desired int
}

// Tag is the tag of the image.
func (d Deployment) Tag() string {
	image, _, _ := strings.Cut(d.Image, "@")
	name := image[strings.LastIndex(image, "/")+1:]
	_, tag, _ := strings.Cut(name, ":")
	return tag
}

// Deployments lists the Deployments of the applications.
func (c *Cluster) Deployments(ctx context.Context) ([]Deployment, error) {
	out, err := run.Output(ctx, c.Runner, c.Kubectl("get", "deployments", "--output", "json"))
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name       string `json:"name"`
				Generation int    `json:"generation"`
			} `json:"metadata"`
			Spec struct {
				Replicas int `json:"replicas"`
				Template struct {
					Spec struct {
						Containers []struct {
							Image string `json:"image"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
			Status struct {
				ObservedGeneration int `json:"observedGeneration"`
				UpdatedReplicas    int `json:"updatedReplicas"`
				AvailableReplicas  int `json:"availableReplicas"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("unexpected answer from kubectl: %w", err)
	}
	deployments := make([]Deployment, 0, len(list.Items))
	for _, item := range list.Items {
		d := Deployment{Name: item.Metadata.Name, Desired: item.Spec.Replicas}
		if len(item.Spec.Template.Spec.Containers) > 0 {
			d.Image = item.Spec.Template.Spec.Containers[0].Image
		}
		// An older generation: the status is from before the last change.
		if item.Status.ObservedGeneration >= item.Metadata.Generation {
			d.Ready = min(item.Status.UpdatedReplicas, item.Status.AvailableReplicas)
		}
		deployments = append(deployments, d)
	}
	return deployments, nil
}

// Release is a Helm release.
type Release struct {
	Name     string `json:"name"`
	Revision string `json:"revision"`
	Updated  string `json:"updated"`
	Status   string `json:"status"`
}

// Releases lists the Helm releases, also those that are stuck or failed.
func (c *Cluster) Releases(ctx context.Context) ([]Release, error) {
	out, err := run.Output(ctx, c.Runner, c.Helm("list", "--deployed", "--failed", "--pending", "--uninstalling", "--output", "json"))
	if err != nil {
		return nil, err
	}
	var releases []Release
	if err := json.Unmarshal(out, &releases); err != nil {
		return nil, fmt.Errorf("unexpected answer from helm: %w", err)
	}
	return releases, nil
}
