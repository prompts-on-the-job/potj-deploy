package commands

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAwait(t *testing.T) {
	answer, err := await(t.Context(), func() (string, error) { return "yes", nil })
	require.NoError(t, err)
	require.Equal(t, "yes", answer)

	// Ctrl-C cancels the context; the read of the terminal does not end.
	ctx, stop := context.WithCancel(t.Context())
	blocked := make(chan struct{})
	defer close(blocked)
	_, err = await(ctx, func() (string, error) {
		stop()
		<-blocked
		return "too late", nil
	})
	require.ErrorIs(t, err, context.Canceled)
}
