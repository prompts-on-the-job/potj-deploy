// Package runtest has a fake run.Runner for tests.
package runtest

import (
	"context"
	"fmt"
	"io"
	"strings"

	"promptsonthejob.nl/deploy/internal/run"
)

// Reply is the result of a command.
type Reply struct {
	Stdout string
	Err    error
	// Do, if set, runs before the reply, for a closer look at the command.
	Do func(run.Command)
}

// Runner answers commands from Replies and remembers them. The key is the
// start of the command, as Command.String shows it; the longest one wins. A
// command without a reply fails.
type Runner struct {
	Replies  map[string]Reply
	Commands []run.Command
}

// Run implements run.Runner.
func (r *Runner) Run(_ context.Context, command run.Command) error {
	r.Commands = append(r.Commands, command)
	line, best, found := command.String(), "", false
	for prefix := range r.Replies {
		if strings.HasPrefix(line, prefix) && len(prefix) >= len(best) {
			best, found = prefix, true
		}
	}
	if !found {
		return fmt.Errorf("unexpected command: %s", line)
	}
	reply := r.Replies[best]
	if reply.Do != nil {
		reply.Do(command)
	}
	if command.Stdout != nil {
		if _, err := io.WriteString(command.Stdout, reply.Stdout); err != nil {
			return err
		}
	}
	return reply.Err
}

// Lines returns the commands that ran, as they can be typed in a shell.
func (r *Runner) Lines() []string {
	lines := make([]string, 0, len(r.Commands))
	for _, command := range r.Commands {
		lines = append(lines, command.String())
	}
	return lines
}
