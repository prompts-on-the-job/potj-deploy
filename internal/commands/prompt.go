package commands

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/secret"
)

// terminal returns the file descriptor of stdin if that is a terminal.
func (a *App) terminal() (int, bool) {
	file, ok := a.Stdin.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return 0, false
	}
	return int(file.Fd()), true
}

func yesFlag() cli.Flag {
	return &cli.BoolFlag{Name: "yes", Usage: "don't ask before changing production"}
}

// confirm asks before a change of production.
func (a *App) confirm(cmd *cli.Command, env *environment.Environment, what string) error {
	if env.Name != "production" {
		return nil
	}
	a.notef("This changes production: %s\n", what)
	if cmd.Bool("yes") {
		return nil
	}
	if _, ok := a.terminal(); !ok {
		return errors.New("can't ask for confirmation without a terminal: use --yes")
	}
	a.notef("Type production to go on: ")
	answer, err := readLine(a.Stdin)
	if err != nil {
		return err
	}
	if answer != env.Name {
		return errors.New("not confirmed, nothing was changed")
	}
	return nil
}

// readLine reads byte by byte: what follows the line is for the next question.
func readLine(in io.Reader) (string, error) {
	var line []byte
	one := make([]byte, 1)
	for {
		n, err := in.Read(one)
		if n == 1 && one[0] == '\n' {
			break
		}
		if n == 1 {
			line = append(line, one[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(line) > 0 {
				break
			}
			return "", err
		}
	}
	return strings.TrimSpace(string(line)), nil
}

// readSecret asks for a secret without showing it, or reads it from a pipe.
func (a *App) readSecret(prompt string) (secret.String, error) {
	var data []byte
	var err error
	if fd, ok := a.terminal(); ok {
		a.notef("%s (not shown): ", prompt)
		data, err = term.ReadPassword(fd)
		a.notef("\n")
	} else {
		data, err = io.ReadAll(io.LimitReader(bufio.NewReader(a.Stdin), 1<<16))
	}
	if err != nil {
		return secret.String{}, fmt.Errorf("can't read the secret: %w", err)
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	return secret.New(value), checkSecret(value)
}

func checkSecret(value string) error {
	var fields map[string]any
	switch {
	case value == "":
		return errors.New("the secret is empty")
	case strings.TrimSpace(value) != value || strings.IndexFunc(value, unicode.IsControl) >= 0:
		return errors.New("the secret starts or ends with a space, or has more than one line: paste only the secret")
	case json.Unmarshal([]byte(value), &fields) == nil:
		return errors.New("this is JSON: paste only the secret itself")
	}
	return nil
}
