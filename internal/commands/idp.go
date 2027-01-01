package commands

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/municipality"
	"promptsonthejob.nl/deploy/internal/scaleway"
	"promptsonthejob.nl/deploy/internal/secret"
)

func (a *App) idp() *cli.Command {
	return &cli.Command{
		Name:  "idp",
		Usage: "manage the identity provider of a municipality (docs/runbooks/update-idp.md)",
		Commands: []*cli.Command{
			{
				Name:      "discover",
				Usage:     "show the endpoints of an identity provider, for its entry in the list",
				ArgsUsage: "ISSUER",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					issuer, err := oneArgument(cmd)
					if err != nil {
						return err
					}
					endpoints, err := municipality.Discover(ctx, a.HTTP, issuer)
					if err != nil {
						return err
					}
					a.printf("%s", endpoints.Text(6))
					return nil
				},
			},
			{
				Name:  "secret",
				Usage: "manage the client secret in Secret Manager",
				Commands: []*cli.Command{
					{
						Name:      "set",
						Usage:     "add a new client secret; asks for it, or reads it from stdin",
						ArgsUsage: "SLUG",
						Flags:     []cli.Flag{environmentFlag(), yesFlag()},
						Action: a.withSecret(func(ctx context.Context, cmd *cli.Command, s *idpSecret) error {
							if err := a.confirm(ctx, cmd, s.env, "a new client secret for "+s.slug); err != nil {
								return err
							}
							return a.setSecret(ctx, s)
						}),
					},
					{
						Name:      "list",
						Usage:     "show the versions of the client secret, not their values",
						ArgsUsage: "SLUG",
						Flags:     []cli.Flag{environmentFlag()},
						Action: a.withSecret(func(ctx context.Context, _ *cli.Command, s *idpSecret) error {
							return a.listVersions(ctx, s)
						}),
					},
					{
						Name:      "disable",
						Usage:     "disable an old version, or the newest to go back to the one before",
						ArgsUsage: "SLUG REVISION",
						Flags:     []cli.Flag{environmentFlag(), yesFlag()},
						Action:    a.disableVersion,
					},
				},
			},
			{
				Name:      "sync",
				Usage:     "copy the client secret from Secret Manager into the cluster now",
				ArgsUsage: "SLUG",
				Flags:     []cli.Flag{environmentFlag(), yesFlag()},
				Action: a.withSecret(func(ctx context.Context, cmd *cli.Command, s *idpSecret) error {
					if err := a.confirm(ctx, cmd, s.env, "the client secret of "+s.slug+" in the cluster"); err != nil {
						return err
					}
					return a.syncSecret(ctx, s)
				}),
			},
			{
				Name:  "apply",
				Usage: "write the identity providers of the last deploy to Keycloak again",
				Description: "Runs the Job potj-idm-config of the last deploy once more, which reads the\n" +
					"client secrets in the cluster. Settings in the list need a deploy.",
				Flags: []cli.Flag{environmentFlag(), yesFlag()},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := noArguments(ctx, cmd); err != nil {
						return err
					}
					env, err := a.environment(cmd)
					if err != nil {
						return err
					}
					if err := a.confirm(ctx, cmd, env, "the realm in Keycloak"); err != nil {
						return err
					}
					return a.applyRealm(ctx, env)
				},
			},
			{
				Name:        "rotate",
				Usage:       "replace the client secret: secret set, sync and apply in one go",
				ArgsUsage:   "SLUG",
				Description: "The old secret stays enabled in Secret Manager, to go back to.",
				Flags:       []cli.Flag{environmentFlag(), yesFlag()},
				Action:      a.withSecret(a.rotate),
			},
		},
	}
}

// idpSecret is the client secret of one municipality.
type idpSecret struct {
	env    *environment.Environment
	slug   string
	ref    municipality.SecretRef
	client *scaleway.Client
	secret *scaleway.Secret
}

// withSecret finds the client secret of the municipality named by the first
// argument.
func (a *App) withSecret(do func(context.Context, *cli.Command, *idpSecret) error) cli.ActionFunc {
	return func(ctx context.Context, cmd *cli.Command) error {
		slug, err := oneArgument(cmd)
		if err != nil {
			return err
		}
		s, err := a.findSecret(ctx, cmd, slug)
		if err != nil {
			return err
		}
		return do(ctx, cmd, s)
	}
}

func (a *App) findSecret(ctx context.Context, cmd *cli.Command, slug string) (*idpSecret, error) {
	if err := municipality.CheckSlug(slug); err != nil {
		return nil, err
	}
	env, err := a.environment(cmd)
	if err != nil {
		return nil, err
	}
	entry, err := findEntry(env, slug)
	if err != nil {
		return nil, err
	}
	ref := entry.IDP.ClientSecretRef
	if ref.Name == "" {
		return nil, fmt.Errorf("the entry of %s names no clientSecretRef", slug)
	}
	if ref.Key == "" {
		ref.Key = municipality.DefaultSecretRef(slug).Key
	}
	c, err := a.credentials(ctx, env)
	if err != nil {
		return nil, err
	}
	client, err := scaleway.New(c, env, a.Scaleway...)
	if err != nil {
		return nil, err
	}
	found, err := client.Secret(ctx, ref.Name)
	if err != nil {
		return nil, err
	}
	return &idpSecret{env: env, slug: slug, ref: ref, client: client, secret: found}, nil
}

// findEntry looks a municipality up in the list of an environment.
func findEntry(env *environment.Environment, slug string) (*municipality.Entry, error) {
	data, err := os.ReadFile(env.MunicipalitiesFile())
	if err != nil {
		return nil, err
	}
	entries, err := municipality.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", env.MunicipalitiesFile(), err)
	}
	entry := municipality.Find(entries, slug)
	if entry == nil {
		return nil, fmt.Errorf("%s is not in the list of %s (is municipalities/ up to date?)", slug, env.Name)
	}
	return entry, nil
}

func (a *App) setSecret(ctx context.Context, s *idpSecret) error {
	value, err := a.readSecret(ctx, "New client secret of "+s.slug)
	if err != nil {
		return err
	}
	return a.addVersion(ctx, s, value)
}

func (a *App) addVersion(ctx context.Context, s *idpSecret, value secret.String) error {
	revision, err := s.client.AddVersion(ctx, s.secret, value)
	if err != nil {
		return err
	}
	a.printf("Revision %d of %s is stored in Secret Manager\n", revision, s.secret.Name)
	return nil
}

func (a *App) listVersions(ctx context.Context, s *idpSecret) error {
	versions, err := s.client.Versions(ctx, s.secret)
	if err != nil {
		return err
	}
	if len(versions) == 0 {
		a.printf("%s has no value yet\n", s.secret.Name)
		return nil
	}
	table := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "REVISION\tSTATUS\tCREATED")
	used := false
	for _, v := range versions {
		note := ""
		if v.Enabled() && !used {
			used, note = true, "  (in use)"
		}
		_, _ = fmt.Fprintf(table, "%d\t%s\t%s%s\n", v.Revision, v.Status, v.Created.Local().Format("2006-01-02 15:04"), note)
	}
	return table.Flush()
}

func (a *App) disableVersion(ctx context.Context, cmd *cli.Command) error {
	if cmd.Args().Len() != 2 {
		return fmt.Errorf("expected %s", cmd.ArgsUsage)
	}
	number, err := strconv.ParseUint(cmd.Args().Get(1), 10, 32)
	if err != nil {
		return fmt.Errorf("%q is not a revision: see potj idp secret list", cmd.Args().Get(1))
	}
	revision := uint32(number)
	s, err := a.findSecret(ctx, cmd, cmd.Args().First())
	if err != nil {
		return err
	}
	versions, err := s.client.Versions(ctx, s.secret)
	if err != nil {
		return err
	}
	var enabled []uint32 // newest first
	found := false
	for _, v := range versions {
		if v.Enabled() {
			enabled = append(enabled, v.Revision)
			found = found || v.Revision == revision
		}
	}
	if !found {
		return fmt.Errorf("revision %d of %s is not enabled", revision, s.secret.Name)
	}
	if len(enabled) == 1 {
		return fmt.Errorf("revision %d is the only enabled one: without it the next deploy fails", revision)
	}
	back := enabled[0] == revision
	what := fmt.Sprintf("disable revision %d of %s", revision, s.secret.Name)
	if back {
		what += fmt.Sprintf(", which is in use, and go back to revision %d", enabled[1])
	}
	if err := a.confirm(ctx, cmd, s.env, what); err != nil {
		return err
	}
	if err := s.client.Disable(ctx, s.secret, revision); err != nil {
		return err
	}
	a.printf("Revision %d of %s is disabled\n", revision, s.secret.Name)
	if back {
		a.printf("Revision %d is now the latest. To use it:\n"+
			"  potj idp sync %s --env %s\n  potj idp apply --env %[3]s\n", enabled[1], s.slug, s.env.Name)
	}
	return nil
}

func (a *App) syncSecret(ctx context.Context, s *idpSecret) error {
	cluster := a.cluster(s.env)
	if err := cluster.Refresh(ctx, s.ref.Name); err != nil {
		return err
	}
	value, err := cluster.SecretValue(ctx, s.ref.Name, s.ref.Key)
	if err != nil {
		return err
	}
	same, err := s.client.IsCurrent(ctx, s.secret, value)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("the cluster has another value for %s than Secret Manager", s.ref.Name)
	}
	a.printf("The cluster has the latest value of %s\n", s.ref.Name)
	return nil
}

func (a *App) applyRealm(ctx context.Context, env *environment.Environment) error {
	a.notef("Running the Job potj-idm-config\n")
	if err := a.cluster(env).ApplyRealm(ctx); err != nil {
		return fmt.Errorf("%w (potj logs idm-config --env %s)", err, env.Name)
	}
	a.printf("Keycloak has the identity providers of %s\n", env.Name)
	return nil
}

func (a *App) rotate(ctx context.Context, cmd *cli.Command, s *idpSecret) error {
	// Find out what would go wrong before changing anything.
	cluster := a.cluster(s.env)
	if _, err := cluster.ExternalSecret(ctx, s.ref.Name); err != nil {
		return err
	}
	if _, err := cluster.CheckRealm(ctx); err != nil {
		return err
	}
	versions, err := s.client.Versions(ctx, s.secret)
	if err != nil {
		return err
	}
	if err := a.confirm(ctx, cmd, s.env, "the client secret of "+s.slug); err != nil {
		return err
	}
	if err := a.setSecret(ctx, s); err != nil {
		return err
	}
	// From here Secret Manager is ahead of Keycloak: say how to go on.
	if err := a.syncSecret(ctx, s); err != nil {
		return fmt.Errorf("%w\nThe new secret is stored, but not in use. Go on with:\n"+
			"  potj idp sync %s --env %s\n  potj idp apply --env %[3]s", err, s.slug, s.env.Name)
	}
	if err := a.applyRealm(ctx, s.env); err != nil {
		return fmt.Errorf("%w\nThe new secret is not in use yet. Go on with:\n  potj idp apply --env %s", err, s.env.Name)
	}
	a.printf("\nNow sign in at https://www.%s/ as a user of %s, in a private window.\n", s.env.Domain, s.slug)
	for _, v := range versions {
		if v.Enabled() {
			a.printf("If that works, have the old secret removed from the identity provider, and run:\n"+
				"  potj idp secret disable %s %d --env %s\n", s.slug, v.Revision, s.env.Name)
			break
		}
	}
	return nil
}
