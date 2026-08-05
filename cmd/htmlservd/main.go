package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/benedict2310/htmlctl/internal/observability"
	"github.com/benedict2310/htmlctl/internal/server"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("htmlservd", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", "", "Path to config file")
	requireAuth := fs.Bool("require-auth", false, "Fail startup when api.token is not configured")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := server.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	if *requireAuth && strings.TrimSpace(cfg.APIToken) == "" {
		return fmt.Errorf("api authentication required but no token is configured (set api.token or HTMLSERVD_API_TOKEN)")
	}

	otelCtx, otelCancel := context.WithTimeout(context.Background(), 5*time.Second)
	otelShutdown, otelEnabled, err := observability.Configure(otelCtx)
	otelCancel()
	if err != nil {
		return fmt.Errorf("configure OpenTelemetry: %w", err)
	}
	if otelEnabled {
		defer func() {
			if shutdownErr := observability.ShutdownWithTimeout(context.Background(), otelShutdown, 5*time.Second); shutdownErr != nil {
				// This deferred error must not replace the primary server error.
				fmt.Fprintf(os.Stderr, "OpenTelemetry shutdown: %v\n", shutdownErr)
			}
		}()
	}

	logger, err := server.NewLogger(cfg.LogLevel)
	if err != nil {
		return err
	}

	srv, err := server.New(cfg, logger, version)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	return srv.Run(ctx)
}
