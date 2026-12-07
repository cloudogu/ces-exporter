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
	doguclient "github.com/cloudogu/k8s-dogu-lib/v3/client"
	"k8s.io/client-go/rest"
)

// newExportWebhook configures the Multinode admission TLS server using the
// existing Kubernetes and Component clients. It returns nil when the TLS
// directory is unset and reports missing settings or client setup errors.
func newExportWebhook(restConfig *rest.Config, config core.Configuration, kube kubernetesClient, components ecosystemComponentClient) (*http.Server, error) {
	settings := config.ExportWebhook
	if settings.CertDir == "" {
		return nil, nil
	}
	if settings.SidecarImage == "" || settings.PublicKeyConfigMap == "" || settings.PublicKeyDataKey == "" {
		return nil, fmt.Errorf("export webhook requires a sidecar image and public key ConfigMap name and data key")
	}
	dogus, err := doguclient.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("create export webhook Dogu client: %w", err)
	}
	handler := exportwebhook.NewHandler(exportwebhook.Config{
		Namespace: config.Namespace, SidecarImage: settings.SidecarImage,
		PublicKeyConfigMap: settings.PublicKeyConfigMap, PublicKeyDataKey: settings.PublicKeyDataKey,
	}, kube.CoreV1().ConfigMaps(config.Namespace), discovery.New(kube, dogus, components))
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
