package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/fredrir/infra/internal/cli"
	"github.com/fredrir/infra/internal/terminal"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, cli.ErrNothingPending) {
			fmt.Fprintln(os.Stderr, terminal.For(os.Stderr).Paint(terminal.Red, "infra:"), cli.ErrorMessage(err))
		}
		os.Exit(cli.ExitCode(err))
	}
}
