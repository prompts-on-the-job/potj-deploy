package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"go.yaml.in/yaml/v3"

	"promptsonthejob.nl/deploy/internal/run"
)

// ExternalSecret is the state of a copy of a secret in Secret Manager.
type ExternalSecret struct {
	Refreshed string // when it was last read
	Ready     bool
	Reason    string // for example SecretSynced
}

// ExternalSecret returns the state of an ExternalSecret.
func (c *Cluster) ExternalSecret(ctx context.Context, name string) (*ExternalSecret, error) {
	out, err := run.Output(ctx, c.Runner, c.Kubectl("get", "externalsecret", name, "--output", "json"))
	if err != nil {
		return nil, err
	}
	var object struct {
		Status struct {
			RefreshTime string `json:"refreshTime"`
			Conditions  []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if json.Unmarshal(out, &object) != nil {
		return nil, errors.New("unexpected answer from kubectl")
	}
	state := &ExternalSecret{Refreshed: object.Status.RefreshTime}
	for _, condition := range object.Status.Conditions {
		if condition.Type == "Ready" {
			state.Ready, state.Reason = condition.Status == "True", condition.Reason
		}
	}
	return state, nil
}

// Sleep waits, or returns early with an error if ctx ends. Tests replace it.
var Sleep = func(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Refresh makes External Secrets read a secret again now, and waits for it.
func (c *Cluster) Refresh(ctx context.Context, name string) error {
	before, err := c.ExternalSecret(ctx, name)
	if err != nil {
		return err
	}
	mark := fmt.Sprintf("force-sync=%d", time.Now().UnixNano())
	if _, err := run.Output(ctx, c.Runner, c.Kubectl("annotate", "externalsecret", name, mark, "--overwrite")); err != nil {
		return err
	}
	state := before
	for range 30 {
		if err := Sleep(ctx, 2*time.Second); err != nil {
			return err
		}
		if state, err = c.ExternalSecret(ctx, name); err != nil {
			return err
		}
		if state.Ready && state.Refreshed != before.Refreshed {
			return nil
		}
	}
	return fmt.Errorf("external secret %s was not refreshed within a minute (%s)", name, state.Reason)
}

// SecretValue returns one value of a Kubernetes Secret.
func (c *Cluster) SecretValue(ctx context.Context, name, key string) ([]byte, error) {
	out, err := run.Output(ctx, c.Runner, c.Kubectl("get", "secret", name, "--output", "json"))
	if err != nil {
		return nil, err
	}
	var object struct {
		Data map[string][]byte `json:"data"`
	}
	// The JSON error could quote the secret.
	if json.Unmarshal(out, &object) != nil {
		return nil, errors.New("unexpected answer from kubectl")
	}
	value, ok := object.Data[key]
	if !ok {
		return nil, fmt.Errorf("secret %s has no key %s", name, key)
	}
	return value, nil
}

// JobState is how far a Job is.
type JobState int

// The states of a Job.
const (
	JobMissing JobState = iota
	JobRunning
	JobComplete
	JobFailed
)

// Job returns the state of a Job.
func (c *Cluster) Job(ctx context.Context, name string) (JobState, error) {
	out, err := run.Output(ctx, c.Runner, c.Kubectl("get", "job", name, "--ignore-not-found", "--output", "json"))
	if err != nil {
		return JobMissing, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return JobMissing, nil
	}
	var object struct {
		Status struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &object); err != nil {
		return JobMissing, fmt.Errorf("unexpected answer from kubectl: %w", err)
	}
	for _, condition := range object.Status.Conditions {
		switch {
		case condition.Status != "True":
		case condition.Type == "Complete":
			return JobComplete, nil
		case condition.Type == "Failed":
			return JobFailed, nil
		}
	}
	return JobRunning, nil
}

// WaitJob waits until a Job ends, and returns an error if it failed.
func (c *Cluster) WaitJob(ctx context.Context, name string, timeout time.Duration) error {
	const interval = 3 * time.Second
	for range timeout / interval {
		state, err := c.Job(ctx, name)
		switch {
		case err != nil:
			return err
		case state == JobComplete:
			return nil
		case state == JobFailed:
			return fmt.Errorf("the Job %s failed", name)
		case state == JobMissing:
			return fmt.Errorf("the Job %s is gone: did a deploy start?", name)
		}
		if err := Sleep(ctx, interval); err != nil {
			return err
		}
	}
	return fmt.Errorf("the Job %s did not end within %s", name, timeout)
}

const (
	realmRelease = "potj-idm"
	realmJob     = "potj-idm-config"
)

// ApplyRealm runs the Job that writes the realm to Keycloak again, exactly as
// the last deploy did: it takes the Job from the Helm release in the cluster,
// not from the chart in the checkout. It needs no new revision of the release.
func (c *Cluster) ApplyRealm(ctx context.Context) error {
	job, err := c.CheckRealm(ctx)
	if err != nil {
		return err
	}
	if _, err := run.Output(ctx, c.Runner, c.Kubectl("delete", "job", realmJob, "--ignore-not-found")); err != nil {
		return err
	}
	create := c.Kubectl("create", "--filename", "-")
	create.Stdin = bytes.NewReader(job)
	if _, err := run.Output(ctx, c.Runner, create); err != nil {
		return err
	}
	return c.WaitJob(ctx, realmJob, 15*time.Minute)
}

// CheckRealm returns the Job of the realm, or an error if it can't run now
// because a deploy is busy or has failed.
func (c *Cluster) CheckRealm(ctx context.Context) ([]byte, error) {
	releases, err := c.Releases(ctx)
	if err != nil {
		return nil, err
	}
	status := "missing"
	for _, release := range releases {
		if release.Name == realmRelease {
			status = release.Status
		}
	}
	if status != "deployed" {
		return nil, fmt.Errorf("the release %s is %s, not deployed: wait for the deploy, or fix it first", realmRelease, status)
	}
	if state, err := c.Job(ctx, realmJob); err != nil {
		return nil, err
	} else if state == JobRunning {
		return nil, fmt.Errorf("the Job %s is already running: wait for it", realmJob)
	}
	hooks, err := run.Output(ctx, c.Runner, c.Helm("get", "hooks", realmRelease))
	if err != nil {
		return nil, err
	}
	return findJob(hooks, realmJob)
}

// findJob returns the manifest of one Job from a file with several objects.
func findJob(manifests []byte, name string) ([]byte, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(manifests))
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("the release %s has no Job %s", realmRelease, name)
		}
		if err != nil {
			return nil, fmt.Errorf("unexpected answer from helm: %w", err)
		}
		var object struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		if document.Decode(&object) == nil && object.Kind == "Job" && object.Metadata.Name == name {
			return yaml.Marshal(&document)
		}
	}
}
