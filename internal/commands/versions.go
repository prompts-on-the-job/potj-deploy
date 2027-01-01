package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/versions"
)

func (a *App) versions() *cli.Command {
	return &cli.Command{
		Name:  "versions",
		Usage: "change the versions of the applications (docs/runbooks/upgrade-apps.md)",
		Commands: []*cli.Command{{
			Name:  "set",
			Usage: "check that the images exist and change infra/versions.yaml",
			Description: "For staging and production together. Review the change and open a pull request\n" +
				"yourself.",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "kikos", Usage: "`VERSION` of prompts-on-the-job: server, assets and embeddings"},
				&cli.StringFlag{Name: "mcp", Usage: "`VERSION` of potj-mcp"},
			},
			Action: a.setVersions,
		}},
	}
}

func (a *App) setVersions(ctx context.Context, cmd *cli.Command) error {
	if err := noArguments(ctx, cmd); err != nil {
		return err
	}
	root, err := environment.FindRoot(a.Dir)
	if err != nil {
		return err
	}
	now, err := versions.Read(root)
	if err != nil {
		return err
	}
	next := *now
	changed := false
	for _, app := range []struct {
		flag, repository string
		value            *string
	}{
		{"kikos", "prompts-on-the-job", &next.Kikos},
		{"mcp", "potj-mcp", &next.MCP},
	} {
		// A release is called v0.19.0, its images 0.19.0.
		tag := strings.TrimPrefix(cmd.String(app.flag), "v")
		if tag == "" {
			continue
		}
		if err := versions.CheckTag(tag); err != nil {
			return err
		}
		changed = true
		if tag == *app.value {
			a.printf("%s: %s, as before\n", app.repository, tag)
			continue
		}
		a.printf("%s: %s → %s\n  https://github.com/prompts-on-the-job/%[1]s/compare/v%[2]s...v%[3]s\n", app.repository, *app.value, tag)
		*app.value = tag
	}
	if !changed {
		return errors.New("name a version: --kikos, --mcp or both")
	}
	// Both, also when one changes: they are deployed together.
	registry := &versions.Registry{Client: a.HTTP, URL: a.Registry}
	missing, err := registry.Missing(ctx, &next)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("not on ghcr.io, so nothing was changed: %s", strings.Join(missing, ", "))
	}
	a.printf("All images are on ghcr.io\n")
	if next == *now {
		return nil
	}
	if err := next.Write(root); err != nil {
		return err
	}
	a.printf("Changed %s\n", versions.Path(root))
	return nil
}
