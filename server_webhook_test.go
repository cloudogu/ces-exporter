package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/internal/exportwebhook"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
)

func TestNewServerConfiguresMultinodeExportWebhook(t *testing.T) {
	oldGetConfig := ctrl.GetConfig
	t.Cleanup(func() { ctrl.GetConfig = oldGetConfig })
	ctrl.GetConfig = func() (*rest.Config, error) { return &rest.Config{}, nil }

	config := core.Configuration{Namespace: "ecosystem"}
	webhook, err := newExportWebhook(config, nil, nil)
	require.NoError(t, err)
	require.Nil(t, webhook)

	certDir := t.TempDir()
	config.ExportWebhook.CertDir = certDir
	_, err = newServer(config)
	require.ErrorContains(t, err, "export webhook requires a sidecar image and public key ConfigMap name and data key")

	config.ExportWebhook.SidecarImage = "test-sidecar"
	config.ExportWebhook.PublicKeyConfigMap = "importer-key"
	config.ExportWebhook.PublicKeyDataKey = "publicKey"
	srv, err := newServer(config)
	require.NoError(t, err)
	require.NotNil(t, srv.exportWebhook)
	require.NotNil(t, srv.controllerProvider.(*multinodeControllerProvider).podRestarter)
	require.Equal(t, ":9443", srv.exportWebhook.Addr)
	require.Equal(t, uint16(tls.VersionTLS12), srv.exportWebhook.TLSConfig.MinVersion)

	recorder := httptest.NewRecorder()
	srv.exportWebhook.Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, exportwebhook.Path, nil))
	require.Equal(t, http.StatusMethodNotAllowed, recorder.Code)

	getCertificate := srv.exportWebhook.TLSConfig.GetCertificate
	_, err = getCertificate(nil)
	require.ErrorIs(t, err, os.ErrNotExist)

	tlsFixture := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(tlsFixture.Close)
	keyPair := tlsFixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(keyPair.PrivateKey)
	require.NoError(t, err)
	certPath := filepath.Join(certDir, "tls.crt")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: keyPair.Certificate[0]}), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(certDir, "tls.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600))

	cert, err := getCertificate(nil)
	require.NoError(t, err)
	require.Equal(t, keyPair.Certificate, cert.Certificate)

	require.NoError(t, os.Remove(certPath))
	_, err = getCertificate(nil)
	require.ErrorIs(t, err, os.ErrNotExist)
	t.Run("listener startup failure is returned", func(t *testing.T) {
		srv.exportWebhook.Addr = "127.0.0.1:invalid-port"
		require.ErrorContains(t, srv.run(t.Context()), "serve export webhook")
	})
}
