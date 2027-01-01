package commands

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/urfave/cli/v3"
)

// jobs are the Jobs a deploy runs, kept until the next one.
var jobs = map[string]string{
	"setup":      "potj-setup",      // migrations, hubs and their administrators
	"idm-config": "potj-idm-config", // the Keycloak realm
	"db-init":    "potj-db-init",    // extensions, schemas and grants
}

func (a *App) logs() *cli.Command {
	return &cli.Command{
		Name:      "logs",
		Usage:     "show the log of a Job of the last deploy",
		ArgsUsage: "setup|idm-config|db-init",
		Flags: []cli.Flag{
			environmentFlag(),
			&cli.BoolFlag{Name: "follow", Aliases: []string{"f"}, Usage: "keep showing new lines"},
			&cli.StringFlag{Name: "municipality", Usage: "only lines that name `SLUG`"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			job, ok := jobs[cmd.Args().First()]
			if !ok || cmd.Args().Len() != 1 {
				return fmt.Errorf("name one Job: %s", cmd.ArgsUsage)
			}
			env, err := a.environment(cmd)
			if err != nil {
				return err
			}
			args := []string{"logs", "job/" + job}
			if cmd.Bool("follow") {
				args = append(args, "--follow")
			}
			command := a.cluster(env).Kubectl(args...)
			command.Stdout, command.Stderr = a.Stdout, a.Stderr
			slug := cmd.String("municipality")
			if slug == "" {
				return a.Runner.Run(ctx, command)
			}
			filter := newLineFilter(a.Stdout, slug)
			command.Stdout = filter
			if err := a.Runner.Run(ctx, command); err != nil {
				return err
			}
			if err := filter.Flush(); err != nil {
				return err
			}
			if filter.shown == 0 {
				a.notef("No line in the log of %s names %s\n", job, slug)
			}
			return nil
		},
	}
}

// lineFilter passes on the lines that name a municipality, as its slug or as
// in its schema name.
type lineFilter struct {
	out    io.Writer
	words  []string
	buffer []byte
	shown  int
}

func newLineFilter(out io.Writer, slug string) *lineFilter {
	slug = strings.ToLower(slug)
	return &lineFilter{out: out, words: []string{slug, strings.ReplaceAll(slug, "-", "_")}}
}

// Write implements io.Writer.
func (f *lineFilter) Write(data []byte) (int, error) {
	f.buffer = append(f.buffer, data...)
	for {
		end := bytes.IndexByte(f.buffer, '\n')
		if end < 0 {
			return len(data), nil
		}
		if err := f.line(f.buffer[:end+1]); err != nil {
			return 0, err
		}
		f.buffer = f.buffer[end+1:]
	}
}

// Flush handles a last line without a newline.
func (f *lineFilter) Flush() error {
	if len(f.buffer) == 0 {
		return nil
	}
	line := append(f.buffer, '\n')
	f.buffer = nil
	return f.line(line)
}

func (f *lineFilter) line(line []byte) error {
	lower := strings.ToLower(string(line))
	for _, word := range f.words {
		if strings.Contains(lower, word) {
			f.shown++
			_, err := f.out.Write(line)
			return err
		}
	}
	return nil
}
