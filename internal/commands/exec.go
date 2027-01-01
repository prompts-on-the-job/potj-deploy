package commands

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/credentials"
	"promptsonthejob.nl/deploy/internal/run"
)

func (a *App) exec() *cli.Command {
	return &cli.Command{
		Name:      "exec",
		Usage:     "run a program, or a shell, with the credentials of an environment",
		ArgsUsage: "[-- PROGRAM [ARGUMENT...]]",
		Description: "For tofu, scw and the scripts in this repository. Also sets $env, $project_id\n" +
			"and a KUBECONFIG with only the context of the environment, so kubectl and helm\n" +
			"need no --context. Without a program it starts $SHELL.",
		Flags: []cli.Flag{environmentFlag()},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			env, err := a.environment(cmd)
			if err != nil {
				return err
			}
			c, err := a.credentials(ctx, env)
			if err != nil {
				return err
			}
			environ, err := c.Environ(a.Environ, env, a.Home)
			if err != nil {
				return err
			}

			// Without the context the file is empty, so that kubectl does not
			// fall back to another cluster.
			config, err := a.cluster(env).Config(ctx)
			if err != nil {
				a.notef("No cluster access: %v\nRun potj kubeconfig --env %s, then start this again.\n", err, env.Name)
				config = nil
			}
			dir, err := os.MkdirTemp("", "potj-")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(dir) }()
			kubeconfig := filepath.Join(dir, "kubeconfig")
			if err := os.WriteFile(kubeconfig, config, 0o600); err != nil {
				return err
			}
			environ = append(credentials.Without(environ, "KUBECONFIG"), "KUBECONFIG="+kubeconfig)

			program := cmd.Args().Slice()
			if len(program) == 0 {
				shell, _ := a.Lookup("SHELL")
				if shell == "" {
					shell = "/bin/sh"
				}
				program = []string{shell}
				a.notef("Shell for %s; leave it with exit\n", env.Name)
			}
			// The program gets Ctrl-C from the terminal itself, and decides.
			ctx, stop := signal.NotifyContext(context.WithoutCancel(ctx), syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			err = a.Runner.Run(ctx, run.Command{
				Name: program[0], Args: program[1:], Env: environ,
				Stdin: a.Stdin, Stdout: a.Stdout, Stderr: a.Stderr,
			})
			var failed *run.Error
			if errors.As(err, &failed) && failed.Code > 0 {
				return ExitError(failed.Code)
			}
			return err
		},
	}
}
