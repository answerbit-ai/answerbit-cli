// Command answerbit is the official CLI for Answerbit GEO Agent and OpenAPI.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/answerbit-ai/answerbit-cli/internal/cli"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
)

func main() {
	os.Exit(run())
}

func run() int {
	factory, err := cli.NewDefaultFactory()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitcode.General
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := cli.NewRootCommand(factory)
	if err := cmd.ExecuteContext(ctx); err != nil {
		cli.PrintError(factory, err)
		return exitcode.FromError(err)
	}
	return exitcode.OK
}
