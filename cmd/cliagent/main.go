package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/fmotalleb/clirelay-companion/internal/app"
	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"golang.org/x/term"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, cancel := signal.NotifyContext(context.Background(), platform.ShutdownSignals()...)
	defer cancel()
	args := os.Args[1:]
	// Close a cancelled interactive command even if its terminal read is
	// blocked. Daemon cancellation is handled by its graceful shutdown path.
	if len(args) > 0 && args[0] != "daemon" && term.IsTerminal(int(os.Stdin.Fd())) {
		fd := int(os.Stdin.Fd())
		if state, err := term.GetState(fd); err == nil {
			interrupt := make(chan os.Signal, 1)
			signal.Notify(interrupt, os.Interrupt)
			defer signal.Stop(interrupt)
			go func() {
				<-interrupt
				_ = term.Restore(fd, state)
				os.Exit(130)
			}()
		}
	}
	return app.Run(ctx, args, os.Stdin, os.Stdout, os.Stderr)
}
