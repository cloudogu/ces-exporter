package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cloudogu/ces-exporter/configuration"
	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/export"
	"github.com/cloudogu/ces-exporter/maintenance"
	"github.com/cloudogu/ces-exporter/systeminfo"
	bup "github.com/cloudogu/k8s-backup-lib/api/v1"
	componentEcoClient "github.com/cloudogu/k8s-component-lib/client"
	ecoSystemV2 "github.com/cloudogu/k8s-dogu-lib/v2/client"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
)

const (
	regKeyApi                  = "/config/ces-exporter/authentication/api_key"
	regKeySsh                  = "/config/ces-exporter/authentication/public_key"
	regKeyVolumeIncreaseFactor = "/config/ces-exporter/volumeIncreaseFactor"
	sshKeyFileMode             = fs.FileMode(0600)
	authorizedKeys             = "/root/.ssh/authorized_keys"
)

type ecosystemComponentClient interface {
	componentEcoClient.ComponentV1Alpha1Interface
}

type ecosystemDogusClient interface {
	ecoSystemV2.EcoSystemV2Interface
}

type kubernetesClient interface {
	kubernetes.Interface
}

type controllerProvider interface {
	createControllers(ctx context.Context) (*systeminfo.Controller, *configuration.Controller, *maintenance.Controller, *export.Controller, *export.ControllerV2)
}

// server runs the exporter HTTP API and optional HTTPS admission endpoint.
type server struct {
	config             *core.Configuration
	controllerProvider controllerProvider
	exportWebhook      *http.Server
}

// newServer creates the exporter for the configured CES mode and returns
// initialization failures before serving requests.
func newServer(config core.Configuration) (*server, error) {
	var provider controllerProvider
	var webhook *http.Server
	if config.IsClassic {
		var err error
		provider, err = newClassicControllerProvider(&config)
		if err != nil {
			return nil, fmt.Errorf("failed to create classic server: %w", err)
		}
	} else {
		err := bup.AddToScheme(scheme.Scheme)
		if err != nil {
			return nil, fmt.Errorf("failed to register BackupSchedule scheme: %w", err)
		}

		multinode, err := newMultinodeControllerProvider(config)
		if err != nil {
			return nil, fmt.Errorf("failed to create multinode controller provider: %w", err)
		}
		provider = multinode
		webhook = multinode.exportWebhook
	}
	return &server{
		controllerProvider: provider,
		config:             &config,
		exportWebhook:      webhook,
	}, nil
}

// run serves the exporter until context cancellation or process termination.
// It shuts down both listeners and returns unexpected admission listener errors.
func (s *server) run(ctx context.Context) error {
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()

	srv := s.createEndpoints(ctx)

	httpServer := &http.Server{
		Addr:    ":8080",
		Handler: srv,
	}
	go func() {
		slog.Info(fmt.Sprintf("listening on %s", httpServer.Addr))
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("error start serving.", "err", err)
		}
	}()
	var webhookErrors chan error
	if s.exportWebhook != nil {
		webhookErrors = make(chan error, 1)
		go func() { webhookErrors <- s.exportWebhook.ListenAndServeTLS("", "") }()
	}

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-webhookErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = fmt.Errorf("serve export webhook: %w", err)
		}
	}

	slog.Info("shutting down...")
	shutdownCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if s.exportWebhook != nil {
		if err := s.exportWebhook.Shutdown(shutdownCtx); err != nil {
			slog.Error("error shutting down export webhook", "err", err)
		}
	}
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Error("error shutting down http server.", "err", err)
	}
	return serveErr
}

// createEndpoints initializes the controllers and returns the exporter HTTP
// handler with all API routes mounted under the configured base path.
func (s *server) createEndpoints(ctx context.Context) http.Handler {
	systemInfoController, configController, maintenanceModeController, exportModeController, exportModeControllerV2 := s.controllerProvider.createControllers(ctx)

	authMiddleware := core.NewAuthMiddleware(s.config)

	rootHandler := http.NewServeMux()
	rootHandler.HandleFunc("GET /health", core.Health)

	rootHandler.HandleFunc("GET /system-info", authMiddleware(systemInfoController.GetSystemInfo))

	rootHandler.HandleFunc("GET /configuration", authMiddleware(configController.GetConfig))

	rootHandler.HandleFunc("GET /export/dogu", authMiddleware(exportModeController.GetExportDogu))
	rootHandler.HandleFunc("POST /export/dogu/{doguName}", authMiddleware(exportModeController.SetExportDogu))
	rootHandler.HandleFunc("GET /export/mode", authMiddleware(exportModeController.GetExportMode))

	rootHandler.HandleFunc("GET /maintenance/mode", authMiddleware(maintenanceModeController.GetMaintenanceMode))
	rootHandler.HandleFunc("POST /maintenance/mode", authMiddleware(maintenanceModeController.SetMaintenanceMode))

	if !s.config.IsClassic {
		s.v2Api(rootHandler, authMiddleware, exportModeControllerV2)
	}
	router := http.NewServeMux()
	router.Handle(fmt.Sprintf("%s/", s.config.BasePath), http.StripPrefix(s.config.BasePath, rootHandler))

	return router
}

// v2Api registers the authenticated /v2 routes on the supplied rootHandler.
// The export mode route is available in both modes and uses exportModeController.
// Additional routes are registered only in multinode mode.
func (s *server) v2Api(rootHandler *http.ServeMux, authMiddleware func(http.HandlerFunc) http.HandlerFunc, exportModeController *export.ControllerV2) {
	rootHandler.HandleFunc("GET /v2/export/mode", authMiddleware(exportModeController.GetExportMode))
}
