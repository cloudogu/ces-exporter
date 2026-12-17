package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
)

func TestRunExporter(t *testing.T) {
	oldGetConfig := ctrl.GetConfig
	oldLogger := slog.Default()
	t.Cleanup(func() {
		ctrl.GetConfig = oldGetConfig
		slog.SetDefault(oldLogger)
	})
	ctrl.GetConfig = func() (*rest.Config, error) {
		return &rest.Config{}, nil
	}

	t.Setenv("MODE", "multinode")
	t.Setenv("API_KEY", "myApiKey")
	t.Setenv("NAMESPACE", "ecosystem")
	t.Setenv("BASE_PATH", "/ces-exporter")
	t.Setenv("EXPORT_CRON", "")
	t.Setenv("EXPORT_WEBHOOK_CERT_DIR", "")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runExporter(ctx, func(server *http.Server) error {
			return server.Serve(listener)
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
			require.ErrorIs(t, listener.Close(), net.ErrClosed)
		case <-time.After(5 * time.Second):
			t.Error("exporter did not shut down after cancellation")
		}
	})

	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + listener.Addr().String() + "/ces-exporter/health")
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "healthy", string(body))
}
