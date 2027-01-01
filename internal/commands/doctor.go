package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/run"
)

// warning is a check that does not pass, but does not stop anyone either.
type warning string

func (w warning) Error() string { return string(w) }

func (a *App) doctor() *cli.Command {
	return &cli.Command{
		Name:  "doctor",
		Usage: "check the tools, credentials and cluster access; changes nothing",
		Flags: []cli.Flag{environmentFlag()},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(ctx, cmd); err != nil {
				return err
			}
			env, err := a.environment(cmd)
			if err != nil {
				return err
			}
			failed := 0
			for _, check := range []struct {
				what string
				do   func(context.Context, *environment.Environment) (string, error)
			}{
				{"tools", a.checkTools},
				{"credentials", a.checkCredentials},
				{"cluster", a.checkCluster},
				{"municipality lists", a.checkMunicipalities},
			} {
				detail, err := check.do(ctx, env)
				var warning warning
				if errors.As(err, &warning) {
					a.printf("warn  %s: %s\n", check.what, string(warning))
					continue
				}
				if err != nil {
					failed++
					a.printf("FAIL  %s: %v\n", check.what, err)
					continue
				}
				a.printf("ok    %s: %s\n", check.what, detail)
			}
			if failed > 0 {
				return fmt.Errorf("%d check(s) failed", failed)
			}
			return nil
		},
	}
}

func (a *App) checkTools(context.Context, *environment.Environment) (string, error) {
	tools := []string{"tofu", "kubectl", "helm", "git", "jq", "curl"}
	var missing []string
	for _, tool := range tools {
		if _, err := a.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("not installed: %s", strings.Join(missing, ", "))
	}
	return strings.Join(tools, ", "), nil
}

func (a *App) checkCredentials(ctx context.Context, env *environment.Environment) (string, error) {
	c, err := a.credentials(ctx, env)
	if err != nil {
		return "", err
	}
	if _, err := c.Environ(nil, env, a.Home); err != nil {
		return "", err
	}
	return "from " + c.Source, nil
}

func (a *App) checkCluster(ctx context.Context, env *environment.Environment) (string, error) {
	cluster := a.cluster(env)
	_, err := run.Output(ctx, a.Runner, cluster.Kubectl("get", "deployment", "potj-web", "--output", "name", "--request-timeout", "15s"))
	if err != nil {
		return "", fmt.Errorf("%w (no context %s? run: potj kubeconfig --env %s)", err, env.Context(), env.Name)
	}
	return env.Context(), nil
}

func (a *App) checkMunicipalities(ctx context.Context, env *environment.Environment) (string, error) {
	if _, err := os.Stat(env.MunicipalitiesFile()); err != nil {
		return "", fmt.Errorf("%w (infra/README.md \"Municipality lists\")", err)
	}
	git := func(args ...string) (string, error) {
		out, err := run.Output(ctx, a.Runner, run.Command{Name: "git", Args: append([]string{"-C", env.MunicipalitiesDir()}, args...)})
		fields := strings.Fields(string(out))
		if err == nil && len(fields) == 0 {
			err = fmt.Errorf("git %s: no answer", args[0])
		}
		if err != nil {
			return "", err
		}
		return fields[0], nil
	}
	// ls-remote changes nothing in the checkout, unlike fetch.
	latest, err := git("ls-remote", "origin", "refs/heads/main")
	if err != nil {
		return "", err
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if head != latest {
		return "", warning("municipalities/ is not at the latest main: git -C municipalities pull")
	}
	return "at the latest main", nil
}
