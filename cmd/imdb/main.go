package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Ephigenia/imdb-cli/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := cli.RunWithIO(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if !cli.IsSilent(err) {
			var usageErr *cli.UsageError
			if errors.As(err, &usageErr) {
				fmt.Fprintln(os.Stderr, "Usage: imdb COMMAND [OPTIONS]")
			}
			fmt.Fprintln(os.Stderr, "imdb:", err)
		}
		os.Exit(cli.ExitCode(err))
	}
}
