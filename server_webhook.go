package main

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/internal/exportwebhook"
)

// newExportWebhook configures the Multinode admission TLS server using the
// shared Discovery and Kubernetes client. It returns nil when the TLS
// directory is unset and reports missing webhook settings.
func newExportWebhook(config core.Configuration, kube kubernetesClient, discover discovery.Discovery) (*http.Server, error) {
	settings := config.ExportWebhook
	if settings.CertDir == "" {
		return nil, nil
	}
	if settings.SidecarImage == "" || settings.PublicKeyConfigMap == "" || settings.PublicKeyDataKey == "" {
		return nil, fmt.Errorf("export webhook requires a sidecar image and public key ConfigMap name and data key")
	}
	handler := exportwebhook.NewHandler(exportwebhook.Config{
		Namespace: config.Namespace, SidecarImage: settings.SidecarImage,
		PublicKeyConfigMap: settings.PublicKeyConfigMap, PublicKeyDataKey: settings.PublicKeyDataKey,
	}, kube.CoreV1().ConfigMaps(config.Namespace), discover)
	mux := http.NewServeMux()
	mux.Handle(exportwebhook.Path, handler)

	// Reload mounted certificate files so renewals take effect without restarting.
	certPath := filepath.Join(settings.CertDir, "tls.crt")
	keyPath := filepath.Join(settings.CertDir, "tls.key")
	return &http.Server{
		Addr: ":9443", Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			GetCertificate: func(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
				certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
				if err != nil {
					return nil, err
				}
				return &certificate, nil
			},
		},
	}, nil
}
