package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/kube"
	"promptsonthejob.nl/deploy/internal/municipality"
	"promptsonthejob.nl/deploy/internal/run"
)

func (a *App) municipality() *cli.Command {
	return &cli.Command{
		Name:  "municipality",
		Usage: "add and check municipalities (docs/runbooks/add-municipality.md)",
		Commands: []*cli.Command{
			{
				Name:      "request",
				Usage:     "show what the municipality has to register in its identity provider",
				ArgsUsage: "SLUG",
				Flags:     []cli.Flag{environmentFlag()},
				Action:    a.requestMunicipality,
			},
			{
				Name:      "add",
				Usage:     "add a municipality to the list of an environment",
				ArgsUsage: "SLUG",
				Description: "Changes municipalities/<env>/municipalities.yaml and checks it. Review the change\n" +
					"and open a pull request in that repository yourself.",
				Flags: []cli.Flag{
					environmentFlag(),
					&cli.StringFlag{Name: "name", Usage: "its `NAME`, such as Gemeente Leiden", Required: true},
					&cli.StringSliceFlag{Name: "domain", Usage: "an e-mail `DOMAIN`; repeat for more", Required: true},
					&cli.StringSliceFlag{Name: "admin", Usage: "the e-mail `ADDRESS` of a first administrator; repeat for more"},
					&cli.StringFlag{Name: "issuer", Usage: "the issuer `URL` of its identity provider", Required: true},
					&cli.StringFlag{Name: "client-id", Usage: "the client `ID` there", Required: true},
					&cli.StringSliceFlag{Name: "extra-scope", Usage: "a `SCOPE` on top of openid email profile; repeat for more"},
				},
				Action: a.addMunicipality,
			},
			{
				Name:  "check",
				Usage: "check the lists of both environments, as CI does",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := noArguments(ctx, cmd); err != nil {
						return err
					}
					root, err := environment.FindRoot(a.Dir)
					if err != nil {
						return err
					}
					return a.checkLists(ctx, root)
				},
			},
			{
				Name:      "verify",
				Usage:     "check a municipality in the cluster after a deploy",
				ArgsUsage: "SLUG",
				Flags:     []cli.Flag{environmentFlag()},
				Action:    a.verifyMunicipality,
			},
			{
				Name:        "stray-accounts",
				Usage:       "list accounts with an address outside the domains of their municipality",
				Description: "Only reads. The output has personal data.",
				Flags:       []cli.Flag{environmentFlag()},
				Action:      a.listStrayAccounts,
			},
		},
	}
}

func (a *App) requestMunicipality(_ context.Context, cmd *cli.Command) error {
	slug, err := oneArgument(cmd)
	if err != nil {
		return err
	}
	if err := municipality.CheckSlug(slug); err != nil {
		return err
	}
	env, err := a.environment(cmd)
	if err != nil {
		return err
	}
	broker := fmt.Sprintf("https://auth.%s/realms/potj/broker/%s/endpoint", env.Domain, slug)
	a.printf(`Register a confidential web application with:

  Redirect URI:             %s
  Post-logout redirect URI: %s/logout_response
  Scopes:                   openid email profile
  Claims:                   email in the ID token, the user's address at the municipality
  Client authentication:    client secret, sent in the request body

Please send back:

  - all e-mail domains of the users
  - the e-mail addresses of the first administrators, as sent in the email claim
  - the issuer URL
  - the client ID
  - the client secret, only through an encrypted channel
`, broker, broker)
	return nil
}

func (a *App) addMunicipality(ctx context.Context, cmd *cli.Command) error {
	slug, err := oneArgument(cmd)
	if err != nil {
		return err
	}
	env, err := a.environment(cmd)
	if err != nil {
		return err
	}
	endpoints, err := municipality.Discover(ctx, a.HTTP, cmd.String("issuer"))
	if err != nil {
		return err
	}
	path := env.MunicipalitiesFile()
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data, err = municipality.Append(data, municipality.Entry{
		Slug:           slug,
		Name:           cmd.String("name"),
		Active:         true,
		EmailDomains:   cmd.StringSlice("domain"),
		Administrators: cmd.StringSlice("admin"),
		IDP: municipality.IDP{
			Type:            "oidc",
			Issuer:          cmd.String("issuer"),
			ClientID:        cmd.String("client-id"),
			ClientSecretRef: municipality.DefaultSecretRef(slug),
			ExtraScopes:     cmd.StringSlice("extra-scope"),
			Config:          endpoints,
		},
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	a.printf("Added %s to %s\n", slug, path)
	if endpoints.UserInfoURL == "" {
		a.notef("The identity provider has no userinfo endpoint: the e-mail address must be in the ID token\n")
	}
	if err := a.checkLists(ctx, env.Root); err != nil {
		return fmt.Errorf("the entry is added, but the check fails: %w", err)
	}
	a.printf("Review it, and open a pull request in the repository municipalities.\n")
	return nil
}

func (a *App) checkLists(ctx context.Context, root string) error {
	command := run.Command{
		Name:   filepath.Join(root, "municipalities", "scripts", "check.sh"),
		Args:   []string{root},
		Stdout: a.Stdout, Stderr: a.Stderr,
	}
	// The script needs Python with PyYAML, which uv can supply.
	if _, err := a.LookPath("uv"); err == nil {
		command.Args = append([]string{"run", "--quiet", "--no-project", "--with", "pyyaml", "--", command.Name}, command.Args...)
		command.Name = "uv"
	}
	return a.Runner.Run(ctx, command)
}

func (a *App) verifyMunicipality(ctx context.Context, cmd *cli.Command) error {
	slug, err := oneArgument(cmd)
	if err != nil {
		return err
	}
	env, err := a.environment(cmd)
	if err != nil {
		return err
	}
	entry, err := findEntry(env, slug)
	if err != nil {
		return err
	}
	problems := 0
	show := func(ok bool, format string, args ...any) {
		word := "ok  "
		if !ok {
			word = "FAIL"
			problems++
		}
		a.printf("%s  %s\n", word, fmt.Sprintf(format, args...))
	}
	show(entry.Active, "active in the list")
	cluster := a.cluster(env)
	name := entry.IDP.ClientSecretRef.Name
	if state, err := cluster.ExternalSecret(ctx, name); err != nil {
		show(false, "client secret %s: %v", name, err)
	} else {
		show(state.Ready, "client secret %s: %s at %s", name, state.Reason, state.Refreshed)
	}
	for _, job := range []string{jobs["idm-config"], jobs["setup"]} {
		state, err := cluster.Job(ctx, job)
		if err != nil {
			return err
		}
		show(state == kube.JobComplete, "Job %s completed", job)
	}

	a.printf("\nIn the log of potj-setup (look for warnings about administrators):\n")
	filter := newLineFilter(a.Stdout, slug)
	logs := cluster.Kubectl("logs", "job/"+jobs["setup"])
	logs.Stdout, logs.Stderr = filter, a.Stderr
	if err := a.Runner.Run(ctx, logs); err != nil {
		return err
	}
	if err := filter.Flush(); err != nil {
		return err
	}
	if filter.shown == 0 {
		show(false, "the setup Job did not name %s: was it in the list of the last deploy?", slug)
	}
	if problems > 0 {
		return fmt.Errorf("%s is not ready on %s", slug, env.Name)
	}
	a.printf("\nNow sign in at https://www.%s/ as a test user of %s.\n", env.Domain, slug)
	return nil
}
