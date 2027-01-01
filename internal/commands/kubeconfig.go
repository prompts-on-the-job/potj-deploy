package commands

import (
	"context"
	"path/filepath"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/kube"
	"promptsonthejob.nl/deploy/internal/run"
)

func (a *App) kubeconfig() *cli.Command {
	return &cli.Command{
		Name:  "kubeconfig",
		Usage: "add or update the context of an environment in ~/.kube/config",
		Description: "Takes the cluster and its administrator from the state of the platform stage.\n" +
			"Other contexts and the current context stay as they are.",
		Flags: []cli.Flag{environmentFlag()},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(ctx, cmd); err != nil {
				return err
			}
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
			tofu := func(args ...string) ([]byte, error) {
				return run.Output(ctx, a.Runner, run.Command{
					Name: "tofu", Args: append([]string{"-chdir=" + env.StageDir("platform")}, args...), Env: environ,
				})
			}
			if _, err := tofu("init", "-input=false", "-no-color"); err != nil {
				return err
			}
			config, err := tofu("output", "-raw", "-no-color", "kubeconfig_file")
			if err != nil {
				return err
			}
			path := filepath.Join(a.Home, ".kube", "config")
			if err := kube.UpsertFile(path, config, env.Name, env.Context()); err != nil {
				return err
			}
			a.printf("Context %s is up to date in %s\n", env.Context(), path)
			if other, _ := a.Lookup("KUBECONFIG"); other != "" && other != path {
				a.notef("KUBECONFIG is set to %s, so kubectl and potj use that instead\n", other)
			}
			return nil
		},
	}
}
