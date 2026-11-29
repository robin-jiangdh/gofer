package main

import (
	"context"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/server"
	"github.com/joho/godotenv"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

func main() {
	_ = godotenv.Load()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serverExit := 0
	exitCode := runApplication(ctx, os.Args[1:], os.Stdout, os.Stderr, func() {
		if err := server.RunShared(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "Gofer startup or shutdown failed: %v\n", err)
			serverExit = 1
		}
	})
	if exitCode == 0 {
		exitCode = serverExit
	}
	if exitCode != 0 {
		os.Exit(exitCode)
	}
}

const usage = `Usage:
  gofer                 start the server
  gofer help            show this help
  gofer healthcheck     probe the local /healthz endpoint (container HEALTHCHECK)

Storage:
  gofer storage compress [--dir PATH] [--dry-run]
`

func runApplication(ctx context.Context, args []string, stdout, stderr io.Writer, serve func()) int {
	if len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		_, _ = io.WriteString(stdout, usage)
		return 0
	}
	// Legacy CLI dispatch stays disabled; see docs/single-account.md#retained-but-unreachable-code.
	if len(args) > 0 && args[0] == "storage" && (len(args) < 2 || args[1] != "compress") {
		_, _ = fmt.Fprintln(stderr, "gofer: storage inspection and migration commands are disabled in the single-account runtime")
		return 2
	}
	if handled, exitCode := server.RunStorageCommand(ctx, args, stdout, stderr); handled {
		return exitCode
	}
	if len(args) == 1 && args[0] == "healthcheck" {
		if err := server.ProbeHealth(os.Getenv("GOFER_ADDR")); err != nil {
			_, _ = fmt.Fprintf(stderr, "gofer: unhealthy: %v\n", err)
			return 1
		}
		return 0
	}
	if len(args) != 0 {
		_, _ = fmt.Fprintf(stderr, "gofer: unknown command %q\n\n", strings.Join(args, " "))
		_, _ = io.WriteString(stderr, usage)
		return 2
	}
	serve()
	return 0
}
