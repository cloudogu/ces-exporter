package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func TestExportModeCommands(t *testing.T) {
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "kubectl"), []byte(`#!/bin/sh
printf '%s\n' "$@"
if [ "$EXPORTMODE_TEST_FAIL" = 1 ]; then
    printf 'kubectl failed\n' >&2
    exit 7
fi
cat
`), 0700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("EXPORTMODE_TEST_FAIL", "0")

	t.Run("apply true or false with Kubernetes options", func(t *testing.T) {
		for _, mode := range []string{"true", "false"} {
			var stdout, stderr bytes.Buffer
			require.NoError(t, run(t.Context(), []string{"--kubeconfig", "config", "--context", "test", "--namespace", "ecosystem", mode}, &stdout, &stderr))
			args, manifest, found := strings.Cut(stdout.String(), "apiVersion:")
			require.True(t, found)
			require.Equal(t, "--kubeconfig\nconfig\n--context\ntest\n--namespace\necosystem\napply\n-f\n-\n", args)
			require.Contains(t, manifest, "name: ces-exporter-webhook-config\n")
			require.Contains(t, manifest, `exportMode: "`+mode+`"`)
			require.Empty(t, stderr.String())
		}
	})

	t.Run("delete mode ConfigMap", func(t *testing.T) {
		var stdout bytes.Buffer
		require.NoError(t, run(t.Context(), []string{"none"}, &stdout, io.Discard))
		require.Equal(t, "delete\nconfigmap\nces-exporter-webhook-config\n--ignore-not-found=true\n", stdout.String())
	})

	t.Run("report kubectl failure", func(t *testing.T) {
		t.Setenv("EXPORTMODE_TEST_FAIL", "1")
		var stderr bytes.Buffer
		require.ErrorContains(t, run(t.Context(), []string{"true"}, io.Discard, &stderr), "update export mode using kubectl: exit status 7")
		require.Equal(t, "kubectl failed\n", stderr.String())
	})
}

func TestExportModeArguments(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{name: "missing command", want: "expected one command"},
		{name: "extra command", args: []string{"true", "false"}, want: "expected one command"},
		{name: "unknown command", args: []string{"unknown"}, want: `unknown command "unknown"`},
		{name: "unknown flag", args: []string{"--unknown"}, want: "flag provided but not defined"},
		{name: "missing kubeconfig", args: []string{"--kubeconfig", filepath.Join(t.TempDir(), "missing"), "restart"}, want: "load Kubernetes client configuration"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.ErrorContains(t, run(t.Context(), tt.args, io.Discard, io.Discard), tt.want)
		})
	}
	var stderr bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"--help"}, io.Discard, &stderr))
	require.Contains(t, stderr.String(), "Usage: exportmode")
}

func TestRestartUsesKubeconfig(t *testing.T) {
	var requests atomic.Int32
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			_ = json.NewEncoder(w).Encode(metav1.APIVersions{Versions: []string{"v1"}})
		case "/apis":
			_ = json.NewEncoder(w).Encode(metav1.APIGroupList{})
		case "/api/v1":
			_ = json.NewEncoder(w).Encode(metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{
				{Name: "pods", SingularName: "pod", Kind: "Pod", Namespaced: true},
			}})
		case "/api/v1/namespaces/migration/pods":
			requests.Add(1)
			http.Error(w, "Pods unavailable", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(apiServer.Close)
	config := clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{"test": {Server: apiServer.URL}},
		Contexts: map[string]*clientcmdapi.Context{"test": {Cluster: "test", Namespace: "migration"}},
	}
	file := filepath.Join(t.TempDir(), "config")
	require.NoError(t, clientcmd.WriteToFile(config, file))
	err := run(t.Context(), []string{"--kubeconfig", file, "--context", "test", "restart"}, io.Discard, io.Discard)
	require.ErrorContains(t, err, `list original Pods in namespace "migration"`)
	require.EqualValues(t, 1, requests.Load())
}

func TestExportModeMainHelp(t *testing.T) {
	args, stderr := os.Args, os.Stderr
	output, err := os.CreateTemp(t.TempDir(), "help")
	require.NoError(t, err)
	t.Cleanup(func() {
		os.Args, os.Stderr = args, stderr
		_ = output.Close()
	})
	os.Args = []string{"exportmode", "--help"}
	os.Stderr = output
	main()
	help, err := os.ReadFile(output.Name())
	require.NoError(t, err)
	require.Contains(t, string(help), "Usage: exportmode")
}
