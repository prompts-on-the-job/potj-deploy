// Command potj does the day-to-day tasks of docs/runbooks on staging and
// production.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"promptsonthejob.nl/deploy/internal/commands"
)

func main() {
	os.Exit(run())
}

func run() int {
	// Cancel instead of stopping at once, so temporary files are removed.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	app, err := commands.New()
	if err == nil {
		err = app.Command().Run(ctx, os.Args)
	}
	if err == nil {
		return 0
	}
	var exit commands.ExitError
	if errors.As(err, &exit) {
		return int(exit)
	}
	fmt.Fprintln(os.Stderr, "potj:", err)
	return 1
}
