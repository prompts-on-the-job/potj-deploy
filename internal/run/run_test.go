package run_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/run"
)

func TestCommandString(t *testing.T) {
	c := run.Command{Name: "kubectl", Args: []string{"--context", "admin@potj-staging", "-o", "jsonpath={.a b}", "it's", ""}}
	require.Equal(t, `kubectl --context admin@potj-staging -o 'jsonpath={.a b}' 'it'\''s' ''`, c.String())
}

func TestSystem(t *testing.T) {
	var verbose bytes.Buffer
	system := &run.System{Verbose: &verbose}
	out, err := run.Output(t.Context(), system, run.Command{
		Name: "sh", Args: []string{"-c", "echo $WORD"}, Env: []string{"WORD=hidden"},
	})
	require.NoError(t, err)
	require.Equal(t, "hidden\n", string(out))
	require.Equal(t, "+ sh -c 'echo $WORD'\n", verbose.String())
}

func TestSystemFails(t *testing.T) {
	err := (&run.System{}).Run(t.Context(), run.Command{Name: "sh", Args: []string{"-c", "echo broken >&2; exit 3"}})
	var failed *run.Error
	require.ErrorAs(t, err, &failed)
	require.Equal(t, 3, failed.Code)
	require.EqualError(t, err, "sh: broken")

	err = (&run.System{}).Run(t.Context(), run.Command{Name: "no-such-program"})
	require.ErrorContains(t, err, "no-such-program")
}
