package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/internal/exportwebhook"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
)

func TestExportWebhookLoadsCertificateOnDemand(t *testing.T) {
	config := core.Configuration{Namespace: "ecosystem"}
	srv, err := newExportWebhook(config, nil, nil)
	require.NoError(t, err)
	require.Nil(t, srv)

	config.ExportWebhook = core.ExportWebhookConfiguration{
		CertDir: t.TempDir(), SidecarImage: "test-sidecar",
		PublicKeyConfigMap: "importer-key", PublicKeyDataKey: "publicKey",
	}
	srv, err = newExportWebhook(config, fake.NewSimpleClientset(), nil)
	require.NoError(t, err)
	require.Equal(t, ":9443", srv.Addr)
	require.Equal(t, uint16(tls.VersionTLS12), srv.TLSConfig.MinVersion)
	response := httptest.NewRecorder()
	srv.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, exportwebhook.Path, nil))
	require.Equal(t, http.StatusMethodNotAllowed, response.Code)
	_, err = srv.TLSConfig.GetCertificate(nil)
	require.ErrorIs(t, err, os.ErrNotExist)

	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	keypair := fixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(keypair.PrivateKey)
	require.NoError(t, err)
	certPath := filepath.Join(config.ExportWebhook.CertDir, "tls.crt")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: keypair.Certificate[0]}), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(config.ExportWebhook.CertDir, "tls.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600))
	loaded, err := srv.TLSConfig.GetCertificate(nil)
	require.NoError(t, err)
	require.Equal(t, keypair.Certificate, loaded.Certificate)

	require.NoError(t, os.Remove(certPath))
	_, err = srv.TLSConfig.GetCertificate(nil)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestMultinodeServerWithExportWebhook(t *testing.T) {
	getConfig := ctrl.GetConfig
	t.Cleanup(func() { ctrl.GetConfig = getConfig })
	ctrl.GetConfig = func() (*rest.Config, error) { return &rest.Config{}, nil }
	config := core.Configuration{Namespace: "ecosystem", BasePath: "/ces-exporter"}
	config.ExportWebhook.CertDir = t.TempDir()
	_, err := newServer(config)
	require.ErrorContains(t, err, "export webhook requires a sidecar image and public key ConfigMap name and data key")

	config.ExportWebhook.SidecarImage = "test-sidecar"
	config.ExportWebhook.PublicKeyConfigMap = "importer-key"
	config.ExportWebhook.PublicKeyDataKey = "publicKey"
	srv, err := newServer(config)
	require.NoError(t, err)
	provider := srv.controllerProvider.(*multinodeControllerProvider)
	require.NotNil(t, provider.podRestarter)
	require.Same(t, provider.exportWebhook, srv.exportWebhook)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	srv.exportWebhook.Addr = listener.Addr().String()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err = srv.run(ctx, func(*http.Server) error { return http.ErrServerClosed })
	require.ErrorContains(t, err, "serve export webhook")
	var bindErr *net.OpError
	require.ErrorAs(t, err, &bindErr)
	require.Equal(t, "listen", bindErr.Op)
}

func TestStartCronJobRequiresWebhook(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })

	provider := multinodeControllerProvider{config: &core.Configuration{CronExp: "invalid"}}
	provider.startCronJob(nil)
	require.Empty(t, logs.String())
	provider.exportWebhook = &http.Server{}
	provider.startCronJob(nil)
	require.Contains(t, logs.String(), "failed to start cronjob")
	require.Contains(t, logs.String(), "configured exporter cron expression 'invalid' is invalid")
	logs.Reset()
	provider.config.CronExp = ""
	provider.startCronJob(nil)
	require.Empty(t, logs.String())
}
