package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"

	"github.com/cloudogu/ces-exporter/core"
)

func exitWithError(err error) {
	slog.Error("error starting ces-exporter", "err", err)
	os.Exit(1)
}

func main() {
	if err := runExporter(context.Background(), (*http.Server).ListenAndServe); err != nil {
		exitWithError(err)
	}
}

func runExporter(ctx context.Context, serveHTTP func(*http.Server) error) error {
	config, err := core.ReadConfigFromEnv()
	if err != nil {
		return err
	}

	configureLogger(config)

	srv, err := newServer(config)
	if err != nil {
		return err
	}

	return srv.run(ctx, serveHTTP)
}
