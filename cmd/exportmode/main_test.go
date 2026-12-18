package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunValidatesCommandLine(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		wantError string
	}{
		{name: "help", args: []string{"--help"}},
		{name: "unknown flag", args: []string{"--invalid"}, wantError: "flag provided but not defined"},
		{name: "missing command", wantError: "expected one command"},
		{name: "extra command", args: []string{"true", "none"}, wantError: "expected one command"},
		{name: "unknown command", args: []string{"status"}, wantError: "unknown command \"status\""},
		{name: "restart with missing kubeconfig", args: []string{"--kubeconfig", filepath.Join(t.TempDir(), "missing"), "restart"}, wantError: "load Kubernetes client configuration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			err := run(t.Context(), tc.args, io.Discard, &stderr)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				return
			}
			require.NoError(t, err)
			require.Contains(t, stderr.String(), "Usage: exportmode")
		})
	}
}

func TestRunUpdatesExportModeWithKubectl(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	kubectl := filepath.Join(dir, "kubectl")
	require.NoError(t, os.WriteFile(kubectl, []byte(`#!/bin/sh
printf '%s\n' "$@"
if [ "$1" = "--kubeconfig" ]; then
    shift 6
fi
if [ "$1" = "apply" ]; then
    while IFS= read -r line; do printf '%s\n' "$line"; done
fi
`), 0700))

	for _, command := range []string{"true", "false"} {
		t.Run(command, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := run(t.Context(), []string{"--kubeconfig", "config file", "--context", "source", "--namespace", "ecosystem", command}, &stdout, &stderr)
			require.NoError(t, err)
			require.Empty(t, stderr.String())
			require.Equal(t, "--kubeconfig\nconfig file\n--context\nsource\n--namespace\necosystem\napply\n-f\n-\n"+
				"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ces-exporter-webhook-config\ndata:\n  exportMode: \""+command+"\"\n", stdout.String())
		})
	}

	t.Run("delete ConfigMap", func(t *testing.T) {
		var stdout bytes.Buffer
		require.NoError(t, run(t.Context(), []string{"none"}, &stdout, io.Discard))
		require.Equal(t, "delete\nconfigmap\nces-exporter-webhook-config\n--ignore-not-found=true\n", stdout.String())
	})

	t.Run("propagate kubectl failure", func(t *testing.T) {
		require.NoError(t, os.WriteFile(kubectl, []byte("#!/bin/sh\necho 'access denied' >&2\nexit 7\n"), 0700))
		var stderr bytes.Buffer
		require.ErrorContains(t, run(t.Context(), []string{"true"}, io.Discard, &stderr), "update export mode using kubectl: exit status 7")
		require.Equal(t, "access denied\n", stderr.String())
	})
}

func TestRunRestartUsesNamespaceFromKubeconfig(t *testing.T) {
	const pods = "/api/v1/namespaces/source/pods"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`)
	})
	mux.HandleFunc("GET /apis", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
	})
	mux.HandleFunc("GET /api/v1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"v1","resources":[{"name":"pods","namespaced":true,"kind":"Pod","verbs":["list"]}]}`)
	})
	mux.HandleFunc("GET "+pods, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","message":"test Pod list denial","code":403}`)
	})
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)
	config := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(config, []byte(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: `+api.URL+`
contexts:
- name: export
  context:
    cluster: test
    namespace: source
    user: test
users:
- name: test
  user: {}
`), 0600))

	err := run(t.Context(), []string{"--kubeconfig", config, "--context", "export", "restart"}, io.Discard, io.Discard)
	require.ErrorContains(t, err, `list original Pods in namespace "source": test Pod list denial`)
}
