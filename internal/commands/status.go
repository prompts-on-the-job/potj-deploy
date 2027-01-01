package commands

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/credentials"
	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/run"
	"promptsonthejob.nl/deploy/internal/versions"
)

func (a *App) status() *cli.Command {
	return &cli.Command{
		Name:  "status",
		Usage: "show the versions and releases that run",
		Flags: []cli.Flag{environmentFlag()},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(ctx, cmd); err != nil {
				return err
			}
			env, err := a.environment(cmd)
			if err != nil {
				return err
			}
			_, err = a.showStatus(ctx, env)
			return err
		},
	}
}

func (a *App) verify() *cli.Command {
	return &cli.Command{
		Name:  "verify",
		Usage: "check the versions, releases and public addresses after a deploy",
		Flags: []cli.Flag{environmentFlag()},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(ctx, cmd); err != nil {
				return err
			}
			env, err := a.environment(cmd)
			if err != nil {
				return err
			}
			problems, err := a.showStatus(ctx, env)
			if err != nil {
				return err
			}
			a.printf("\n")
			environ := a.Environ
			if _, set := a.Lookup("SMOKE_TIMEOUT"); !set {
				// The script waits 15 minutes for a new environment.
				environ = append(credentials.Without(environ, "SMOKE_TIMEOUT"), "SMOKE_TIMEOUT=30")
			}
			err = a.Runner.Run(ctx, run.Command{
				Name: filepath.Join(env.Root, "scripts", "smoke.sh"), Args: []string{env.Domain},
				Env: environ, Stdout: a.Stdout, Stderr: a.Stderr,
			})
			var failed *run.Error
			if errors.As(err, &failed) && failed.Code > 0 {
				problems++ // the script says which check
			} else if err != nil {
				return err
			}
			if problems > 0 {
				return fmt.Errorf("%s is not as expected", env.Name)
			}
			return nil
		},
	}
}

// showStatus prints what runs, and returns the number of problems.
func (a *App) showStatus(ctx context.Context, env *environment.Environment) (int, error) {
	want, err := versions.Read(env.Root)
	if err != nil {
		return 0, err
	}
	deployments, err := a.cluster(env).Deployments(ctx)
	if err != nil {
		return 0, err
	}
	releases, err := a.cluster(env).Releases(ctx)
	if err != nil {
		return 0, err
	}

	problems := 0
	note := func(wrong bool, format string, args ...any) string {
		if !wrong {
			return ""
		}
		problems++
		return "  ! " + fmt.Sprintf(format, args...)
	}
	table := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	row := func(format string, args ...any) { _, _ = fmt.Fprintf(table, format+"\n", args...) }
	row("DEPLOYMENT\tVERSION\tREADY\t")
	web := false
	for _, d := range deployments {
		web = web || d.Name == "potj-web"
		tag, known := want.Of(d.Name)
		row("%s\t%s\t%d/%d\t%s%s", d.Name, d.Tag(), d.Ready, d.Desired,
			note(known && d.Tag() != tag, "infra/versions.yaml here has %s", tag),
			note(d.Ready < d.Desired, "not ready"))
	}
	row("\t\t\t")
	row("RELEASE\tREVISION\tSTATUS\tUPDATED")
	for _, r := range releases {
		// Without the fractions of a second and the time zone name.
		row("%s\t%s\t%s\t%.19s%s", r.Name, r.Revision, r.Status, r.Updated, note(r.Status != "deployed", "not deployed"))
	}
	if err := table.Flush(); err != nil {
		return 0, err
	}
	if !web {
		problems++
		a.printf("! there is no Deployment potj-web\n")
	}
	return problems, nil
}
