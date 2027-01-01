package kube_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/kube"
	"promptsonthejob.nl/deploy/internal/run/runtest"
)

func TestDeployments(t *testing.T) {
	runner := &runtest.Runner{Replies: map[string]runtest.Reply{"kubectl": {Stdout: `{"items": [
		{"metadata": {"name": "potj-web", "generation": 3},
		 "spec": {"replicas": 2, "template": {"spec": {"containers": [{"image": "localhost:5000/potj/server:0.19.0@sha256:abc"}]}}},
		 "status": {"observedGeneration": 3, "updatedReplicas": 2, "availableReplicas": 1}},
		{"metadata": {"name": "potj-mcp", "generation": 4},
		 "spec": {"replicas": 1, "template": {"spec": {"containers": [{"image": "localhost:5000/potj/mcp"}]}}},
		 "status": {"observedGeneration": 3, "updatedReplicas": 1, "availableReplicas": 1}}]}`}}}
	deployments, err := kube.New(runner, &environment.Environment{Name: "staging"}).Deployments(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"kubectl --context admin@potj-staging --namespace potj get deployments --output json"}, runner.Lines())
	require.Equal(t, "0.19.0", deployments[0].Tag())
	require.Equal(t, 1, deployments[0].Ready)
	require.Equal(t, 2, deployments[0].Desired)
	require.Empty(t, deployments[1].Tag())
	require.Zero(t, deployments[1].Ready, "the status is of an older generation")
}

func TestReleases(t *testing.T) {
	runner := &runtest.Runner{Replies: map[string]runtest.Reply{"helm": {Stdout: `[{"name": "potj", "revision": "42", "status": "pending-upgrade"}]`}}}
	releases, err := kube.New(runner, &environment.Environment{Name: "production"}).Releases(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"helm --kube-context admin@potj-production --namespace potj list --deployed --failed --pending --uninstalling --output json"}, runner.Lines())
	require.Equal(t, []kube.Release{{Name: "potj", Revision: "42", Status: "pending-upgrade"}}, releases)
}
