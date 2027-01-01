// Package run starts the programs the CLI builds on, such as kubectl.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Command is a program to run. Never put a secret in Args: they are shown, and
// every process on the machine can read them. Use Env or Stdin.
type Command struct {
	Name   string
	Args   []string
	Dir    string
	Env    []string // the whole environment; nil for that of the CLI
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer // nil: shown in the error if the command fails
}

// String shows the command as it can be typed in a shell.
func (c Command) String() string {
	words := []string{quote(c.Name)}
	for _, arg := range c.Args {
		words = append(words, quote(arg))
	}
	return strings.Join(words, " ")
}

func quote(word string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=@,+%", r)
	}
	if word != "" && strings.IndexFunc(word, func(r rune) bool { return !safe(r) }) < 0 {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// Runner runs commands. Tests use a fake one.
type Runner interface {
	Run(ctx context.Context, command Command) error
}

// Error is a command that failed.
type Error struct {
	Name   string
	Code   int // the exit code, or -1
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	if e.Stderr != "" {
		return e.Name + ": " + e.Stderr
	}
	return fmt.Sprintf("%s: %v", e.Name, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// System runs real programs.
type System struct {
	// Verbose, if not nil, gets every command before it runs.
	Verbose io.Writer
}

// Run implements Runner.
func (s *System) Run(ctx context.Context, command Command) error {
	if s.Verbose != nil {
		_, _ = fmt.Fprintln(s.Verbose, "+", command)
	}
	c := exec.CommandContext(ctx, command.Name, command.Args...)
	// Let a cancelled program clean up, such as the state lock of OpenTofu.
	c.Cancel = func() error { return c.Process.Signal(os.Interrupt) }
	c.WaitDelay = time.Minute
	c.Dir, c.Env = command.Dir, command.Env
	c.Stdin, c.Stdout, c.Stderr = command.Stdin, command.Stdout, command.Stderr
	var stderr bytes.Buffer
	if command.Stderr == nil {
		c.Stderr = &stderr
	}
	err := c.Run()
	if err == nil {
		return nil
	}
	failed := &Error{Name: command.Name, Code: -1, Stderr: strings.TrimSpace(stderr.String()), Err: err}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		failed.Code = exit.ExitCode()
	}
	return failed
}

// Output runs a command and returns what it writes to stdout.
func Output(ctx context.Context, runner Runner, command Command) ([]byte, error) {
	var stdout bytes.Buffer
	command.Stdout = &stdout
	err := runner.Run(ctx, command)
	return stdout.Bytes(), err
}
