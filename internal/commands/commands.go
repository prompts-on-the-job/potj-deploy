// Package commands has the commands of potj.
package commands

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/scaleway/scaleway-sdk-go/scw"
	"github.com/urfave/cli/v3"

	"promptsonthejob.nl/deploy/internal/credentials"
	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/kube"
	"promptsonthejob.nl/deploy/internal/run"
	"promptsonthejob.nl/deploy/internal/scaleway"
)

// ExitError is an exit code for the shell. Its message has been shown.
type ExitError int

func (e ExitError) Error() string {
	return fmt.Sprintf("exit code %d", int(e))
}

// App is what the commands use of the world around them.
type App struct {
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Environ  []string
	Lookup   func(string) (string, bool) // a variable
	LookPath func(string) (string, error)
	Runner   run.Runner
	Dir      string // the working directory
	Home     string
	HTTP     *http.Client       // for identity providers and registries
	Registry string             // where the images are
	Scaleway []scw.ClientOption // for tests
}

// New returns the App of this process.
func New() (*App, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &App{
		Stdin:    os.Stdin,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		Environ:  os.Environ(),
		Lookup:   os.LookupEnv,
		LookPath: exec.LookPath,
		Runner:   &run.System{},
		Dir:      dir,
		Home:     home,
		HTTP:     &http.Client{Timeout: 20 * time.Second},
		Registry: "https://ghcr.io",
	}, nil
}

// Command returns the command line interface.
func (a *App) Command() *cli.Command {
	return &cli.Command{
		Name:  "potj",
		Usage: "operate Prompts on the Job on Scaleway (docs/runbooks)",
		Flags: []cli.Flag{&cli.BoolFlag{
			Name:  "verbose",
			Usage: "show the programs that are run",
		}},
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			if system, ok := a.Runner.(*run.System); ok && cmd.Bool("verbose") {
				system.Verbose = a.Stderr
			}
			return ctx, nil
		},
		Writer:    a.Stdout,
		ErrWriter: a.Stderr,
		// The caller shows the error and picks the exit code.
		ExitErrHandler: func(context.Context, *cli.Command, error) {},
		Commands: []*cli.Command{
			a.doctor(),
			a.exec(),
			a.kubeconfig(),
			a.status(),
			a.verify(),
			a.logs(),
			a.municipality(),
			a.idp(),
			a.versions(),
			a.embeddings(),
			a.sql(),
			a.backup(),
		},
	}
}

// environmentFlag is on every command that uses an environment. It has no
// default: nobody should find out afterwards which one they worked on.
func environmentFlag() cli.Flag {
	return &cli.StringFlag{
		Name:      "env",
		Usage:     "`ENVIRONMENT`: staging or production",
		Required:  true,
		Validator: environment.CheckName,
	}
}

func (a *App) environment(cmd *cli.Command) (*environment.Environment, error) {
	root, err := environment.FindRoot(a.Dir)
	if err != nil {
		return nil, err
	}
	return environment.Load(root, cmd.String("env"))
}

func (a *App) cluster(env *environment.Environment) *kube.Cluster {
	return kube.New(a.Runner, env)
}

// credentials returns the keys of an environment, after checking that they are
// for its project.
func (a *App) credentials(ctx context.Context, env *environment.Environment) (*credentials.Credentials, error) {
	c, err := credentials.Load(ctx, env, a.Lookup, a.Runner)
	if err != nil {
		return nil, err
	}
	client, err := scaleway.New(c, env, a.Scaleway...)
	if err != nil {
		return nil, err
	}
	return c, client.CheckProject(ctx)
}

func (a *App) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(a.Stdout, format, args...)
}

// notef is for the person at the terminal, not for a pipe.
func (a *App) notef(format string, args ...any) {
	_, _ = fmt.Fprintf(a.Stderr, format, args...)
}

func noArguments(_ context.Context, cmd *cli.Command) error {
	if cmd.Args().Present() {
		return fmt.Errorf("unexpected argument %q", cmd.Args().First())
	}
	return nil
}

func oneArgument(cmd *cli.Command) (string, error) {
	if cmd.Args().Len() != 1 {
		return "", fmt.Errorf("expected %s", cmd.ArgsUsage)
	}
	return cmd.Args().First(), nil
}
