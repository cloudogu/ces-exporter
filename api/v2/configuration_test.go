package v2

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cloudogu/ces-exporter/configuration"
	"github.com/cloudogu/ces-exporter/core"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	serviceaccountv2 "github.com/cloudogu/k8s-serviceaccount-lib/v2/api/v2"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestOwnerConfigurationRequiresAPIKey(t *testing.T) {
	mux := http.NewServeMux()
	NewController(testNamespace, nil, nil, nil, nil, nil).Register(mux, core.NewAuthMiddleware(&core.Configuration{ApiKey: "test-key"}))
	for _, key := range []string{"", "incorrect"} {
		response := requestOwnerConfiguration(mux, "dogu/example", key)
		require.Equal(t, http.StatusUnauthorized, response.Code)
		require.JSONEq(t, `{"code":401,"message":"Unauthorized"}`, response.Body.String())
	}
}

func requestOwnerConfiguration(mux http.Handler, owner, key string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/v2/configuration/"+owner, nil)
	if key != "" {
		request.Header.Set("X-CES-EXPORTER-API-KEY", key)
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return response
}

func TestOwnerConfigurationExportsDoguDataAndValues(t *testing.T) {
	mux := ownerConfigurationAPI(t, map[string]string{
		doguPath: `{"apiVersion":"k8s.cloudogu.com/v3beta1","kind":"Dogu","metadata":{"name":"example"},"spec":{"doguApiVersion":"v3","name":"official/ignored","values":{"nested":[{}, [], false, null, 922337203685477580812345, 0.1234567890123456789]},"mappedValues":{}}}`,
		configMapPath: `{"items":[
			{"metadata":{"name":"shared","labels":{"k8s.cloudogu.com/dogu.name":"example"}},"data":{"file":"hello\nworld"},"binaryData":{"bytes":"AAEC/w=="}},
			{"metadata":{"name":"first","labels":{"k8s.cloudogu.com/dogu.name":"example","k8s.cloudogu.com/backup-scope":""}}},
			{"metadata":{"name":"foreign","labels":{"k8s.cloudogu.com/dogu.name":"another"}}}]}`,
		secretPath:  `{"items":[{"metadata":{"name":"shared","labels":{"k8s.cloudogu.com/dogu.name":"example"}},"type":"example.org/custom","data":{"key":"AP+A"}}]}`,
		requestPath: requestList(),
	})
	response := requestOwnerConfiguration(mux, "dogu/example", "test-key")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	require.JSONEq(t, `{"resources":[
		{"name":"first","kind":"ConfigMap","data":{},"binaryData":{}},
		{"name":"shared","kind":"ConfigMap","data":{"file":"hello\nworld"},"binaryData":{"bytes":"AAEC/w=="}},
		{"name":"shared","kind":"Secret","type":"example.org/custom","data":{"key":"AP+A"}}],
		"doguValues":{"values":{"nested":[{},[],false,null,922337203685477580812345,0.1234567890123456789]},"mappedValues":{}}}`, response.Body.String())
	require.Contains(t, response.Body.String(), "922337203685477580812345")
	require.Contains(t, response.Body.String(), "0.1234567890123456789")
	var decoded struct {
		Resources []struct {
			Data       map[string]string
			BinaryData map[string]string
		}
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &decoded))
	binary, err := base64.StdEncoding.DecodeString(decoded.Resources[1].BinaryData["bytes"])
	require.NoError(t, err)
	require.Equal(t, []byte{0, 1, 2, 255}, binary)
	secret, err := base64.StdEncoding.DecodeString(decoded.Resources[2].Data["key"])
	require.NoError(t, err)
	require.Equal(t, []byte{0, 255, 128}, secret)
}

const (
	doguPath      = "/apis/k8s.cloudogu.com/v3beta1/namespaces/ecosystem/dogus/example"
	componentPath = "/apis/k8s.cloudogu.com/v1/namespaces/ecosystem/components/example"
	configMapPath = "/api/v1/namespaces/ecosystem/configmaps"
	secretPath    = "/api/v1/namespaces/ecosystem/secrets"
	requestPath   = "/apis/k8s.cloudogu.com/v2/namespaces/ecosystem/serviceaccountrequests"
)

func ownerConfigurationAPI(t *testing.T, replies map[string]string, interceptors ...interceptor.Funcs) *http.ServeMux {
	t.Helper()
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply, ok := replies[r.URL.Path]
		if !ok {
			t.Errorf("unexpected Kubernetes request %s %s", r.Method, r.URL)
			http.Error(w, "unexpected Kubernetes request", http.StatusInternalServerError)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("expected a read, received %s %s", r.Method, r.URL)
		}
		if r.URL.Path == configMapPath || r.URL.Path == secretPath {
			// Check the wire selector independently. Return the entire fixture
			// so these tests also exercise the local ownership check.
			_, component := replies[componentPath]
			checkResourceSelector(t, r, component)
		}
		w.Header().Set("Content-Type", "application/json")
		var status metav1.Status
		if err := json.Unmarshal([]byte(reply), &status); err == nil && status.Kind == "Status" {
			w.WriteHeader(int(status.Code))
		}
		_, err := io.WriteString(w, reply)
		if err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(cluster.Close)

	sareVersion := serviceaccountv2.GroupVersion
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{doguv3.GroupVersion, componentv1.GroupVersion, corev1.SchemeGroupVersion, sareVersion})
	mapper.Add(doguv3.GroupVersion.WithKind("Dogu"), meta.RESTScopeNamespace)
	mapper.Add(componentv1.GroupVersion.WithKind("Component"), meta.RESTScopeNamespace)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("ConfigMap"), meta.RESTScopeNamespace)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	mapper.Add(sareVersion.WithKind("ServiceAccountRequest"), meta.RESTScopeNamespace)
	scheme := runtime.NewScheme()
	require.NoError(t, doguv3.AddToScheme(scheme))
	require.NoError(t, componentv1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, serviceaccountv2.AddToScheme(scheme))
	var reader client.WithWatch
	reader, err := client.NewWithWatch(&rest.Config{Host: cluster.URL}, client.Options{Scheme: scheme, Mapper: mapper})
	require.NoError(t, err)
	for _, overrides := range interceptors {
		reader = interceptor.NewClient(reader, overrides)
	}

	mux := http.NewServeMux()
	controller := NewController(testNamespace, nil, nil, nil, nil, configuration.NewOwnerConfigurationReader(testNamespace, reader))
	controller.Register(mux, core.NewAuthMiddleware(&core.Configuration{ApiKey: "test-key"}))
	return mux
}

func checkResourceSelector(t *testing.T, r *http.Request, component bool) {
	t.Helper()
	selector, err := labels.Parse(r.URL.Query().Get("labelSelector"))
	if err != nil {
		t.Errorf("%s: invalid label selector: %v", r.URL.Path, err)
		return
	}

	const (
		dogu          = "k8s.cloudogu.com/dogu.name"
		componentName = "k8s.cloudogu.com/component.name"
		scope         = "k8s.cloudogu.com/backup-scope"
	)
	for _, test := range []struct {
		labels labels.Set
		want   bool
	}{
		{labels.Set{dogu: "example"}, !component},
		{labels.Set{dogu: "example", scope: "persistent"}, !component},
		{labels.Set{componentName: "example", scope: ""}, component},
		{labels.Set{componentName: "example", scope: "persistent"}, component},
		{labels.Set{componentName: "example"}, false},
		{labels.Set{componentName: "other", scope: ""}, false},
		{labels.Set{dogu: "other", scope: ""}, false},
		{labels.Set{scope: "persistent"}, false},
	} {
		if got := selector.Matches(test.labels); got != test.want {
			t.Errorf("%s: selector %q matches %v = %t, want %t", r.URL.Path, selector, test.labels, got, test.want)
		}
	}
}

func TestOwnerConfigurationExportsCredentials(t *testing.T) {
	for _, test := range []struct {
		kind, consumerType, ownerPath, ownerJSON, ownerLabel, extra string
	}{
		{"dogu", "Dogu", doguPath, v3Owner, "k8s.cloudogu.com/dogu.name", `,"doguValues":{}`},
		{"component", "Component", componentPath, statefulOwner, "k8s.cloudogu.com/component.name", ""},
	} {
		t.Run(test.kind, func(t *testing.T) {
			labeled := credentialSecret("creds", "associated", "uid-1", `"k8s.cloudogu.com/backup-scope":"","`+test.ownerLabel+`":"example"`)
			viaRequest := credentialSecret("scoped", "third", "uid-3", `"k8s.cloudogu.com/backup-scope":"persistent"`)
			unmarked := credentialSecret("unmarked", "second", "uid-2", "")
			replies := map[string]string{
				test.ownerPath: test.ownerJSON,
				configMapPath:  `{"items":[]}`,
				secretPath:     `{"items":[` + labeled + `]}`,
				requestPath: requestList(
					credentialRequest("associated", "uid-1", test.consumerType, "example", "creds"),
					credentialRequest("second", "uid-2", test.consumerType, "example", "unmarked"),
					credentialRequest("third", "uid-3", test.consumerType, "example", "scoped"),
					credentialRequest("foreign", "uid-4", test.consumerType, "other", "other-creds"),
				),
				secretPath + "/creds":    labeled,
				secretPath + "/scoped":   viaRequest,
				secretPath + "/unmarked": unmarked,
			}
			response := requestOwnerConfiguration(ownerConfigurationAPI(t, replies), test.kind+"/example", "test-key")
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			expected := `{"name":"creds","kind":"Secret","type":"Opaque","data":{"password":"AAEC/w=="}},
				{"name":"scoped","kind":"Secret","type":"Opaque","data":{"password":"AAEC/w=="}},
				{"name":"unmarked","kind":"Secret","type":"Opaque","data":{"password":"AAEC/w=="}}`
			require.JSONEq(t, `{"resources":[`+expected+`]`+test.extra+`}`, response.Body.String())
		})
	}
}

const (
	v3Owner       = `{"apiVersion":"k8s.cloudogu.com/v3beta1","kind":"Dogu","metadata":{"name":"example"},"spec":{"doguApiVersion":"v3"}}`
	statefulOwner = `{"apiVersion":"k8s.cloudogu.com/v1","kind":"Component","metadata":{"name":"example","labels":{"k8s.cloudogu.com/stateful-component":"true"}},"spec":{"deployNamespace":"different"}}`
)

func requestList(items ...string) string {
	return `{"apiVersion":"k8s.cloudogu.com/v2","kind":"ServiceAccountRequestList","items":[` + strings.Join(items, ",") + `]}`
}

func credentialRequest(name, uid, kind, owner, secret string) string {
	status := ""
	if secret != "" {
		status = `,"status":{"secretRef":{"name":"` + secret + `"}}`
	}
	return `{"apiVersion":"k8s.cloudogu.com/v2","kind":"ServiceAccountRequest","metadata":{"name":"` + name + `","uid":"` + uid +
		`"},"spec":{"consumerType":"` + kind + `","consumer":"` + owner + `","producer":"database","secretRef":{"name":"desired-only"}}` + status + `}`
}

func credentialSecret(name, request, uid, labels string) string {
	return `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"` + name + `","labels":{` + labels +
		`},"ownerReferences":[{"apiVersion":"k8s.cloudogu.com/v2","kind":"ServiceAccountRequest","name":"` + request + `","uid":"` + uid +
		`","controller":true}]},"type":"Opaque","data":{"password":"AAEC/w=="}}`
}

func TestOwnerConfigurationSelectsMarkedComponentResources(t *testing.T) {
	mux := ownerConfigurationAPI(t, map[string]string{
		componentPath: statefulOwner,
		configMapPath: `{"items":[
			{"metadata":{"name":"b","labels":{"k8s.cloudogu.com/component.name":"example","k8s.cloudogu.com/backup-scope":"persistent"}}},
			{"metadata":{"name":"a","labels":{"k8s.cloudogu.com/component.name":"example","k8s.cloudogu.com/backup-scope":""}}},
			{"metadata":{"name":"unmarked","labels":{"k8s.cloudogu.com/component.name":"example"}}},
			{"metadata":{"name":"foreign","labels":{"k8s.cloudogu.com/dogu.name":"outside","k8s.cloudogu.com/backup-scope":""}}}]}`,
		secretPath: `{"items":[
			{"metadata":{"name":"b","labels":{"k8s.cloudogu.com/component.name":"example","k8s.cloudogu.com/backup-scope":""}},"type":"kubernetes.io/tls","data":{"tls.key":"AAEC/w=="}},
			{"metadata":{"name":"a","labels":{"k8s.cloudogu.com/component.name":"example","k8s.cloudogu.com/backup-scope":"persistent"}},"type":"Opaque"},
			{"metadata":{"name":"unmarked","labels":{"k8s.cloudogu.com/component.name":"example"}}},
			{"metadata":{"name":"foreign","labels":{"k8s.cloudogu.com/component.name":"another","k8s.cloudogu.com/backup-scope":""}}}]}`,
		requestPath: requestList(),
	})
	response := requestOwnerConfiguration(mux, "component/example", "test-key")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"resources":[
		{"name":"a","kind":"ConfigMap","data":{},"binaryData":{}},
		{"name":"b","kind":"ConfigMap","data":{},"binaryData":{}},
		{"name":"a","kind":"Secret","type":"Opaque","data":{}},
		{"name":"b","kind":"Secret","type":"kubernetes.io/tls","data":{"tls.key":"AAEC/w=="}}]}`, response.Body.String())
}

func TestOwnerConfigurationSkipsUnprovisionedCredentials(t *testing.T) {
	mux := ownerConfigurationAPI(t, map[string]string{
		componentPath: statefulOwner,
		configMapPath: `{"items":[]}`,
		secretPath:    `{"items":[` + credentialSecret("pending", "pending-req", "uid-p", `"k8s.cloudogu.com/component.name":"example","k8s.cloudogu.com/backup-scope":""`) + `]}`,
		requestPath: requestList(credentialRequest("missing-req", "uid-m", "Component", "example", "missing"),
			credentialRequest("pending-req", "uid-p", "Component", "example", "")),
		secretPath + "/missing": kubernetesNotFound,
	})
	response := requestOwnerConfiguration(mux, "component/example", "test-key")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"resources":[]}`, response.Body.String())
}

const (
	kubernetesNotFound    = `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"NotFound","code":404}`
	failingKubernetesRead = `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"InternalError","message":"RAW-SECRET-TEST-CANARY","code":500}`
)

func TestOwnerConfigurationRejectsInvalidOrIneligibleOwners(t *testing.T) {
	for _, test := range []struct {
		name, owner string
		replies     map[string]string
		status      int
	}{
		{"unknown type", "secret/example", nil, 400},
		{"invalid name", "dogu/Invalid", nil, 400},
		{"encoded slash", "dogu/ex%2Fample", nil, 400},
		{"unknown dogu", "dogu/example", map[string]string{doguPath: kubernetesNotFound}, 404},
		{"unknown component", "component/example", map[string]string{componentPath: kubernetesNotFound}, 404},
		{"V2 dogu", "dogu/example", map[string]string{doguPath: strings.Replace(v3Owner, `"doguApiVersion":"v3"`, `"doguApiVersion":"v2"`, 1)}, 404},
		{"legacy dogu", "dogu/example", map[string]string{doguPath: strings.Replace(v3Owner, `"doguApiVersion":"v3"`, `"doguApiVersion":""`, 1)}, 404},
		{"unmarked component", "component/example", map[string]string{componentPath: strings.Replace(statefulOwner, `"k8s.cloudogu.com/stateful-component":"true"`, `"irrelevant":"true"`, 1)}, 404},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := requestOwnerConfiguration(ownerConfigurationAPI(t, test.replies), test.owner, "test-key")
			requireConfigurationError(t, response, test.status)
		})
	}
}

func TestOwnerConfigurationFailsWithoutPartialData(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for _, failedPath := range []string{doguPath, configMapPath, secretPath, requestPath, secretPath + "/creds"} {
		t.Run(failedPath, func(t *testing.T) {
			replies := doguCredentialReplies()
			replies[failedPath] = failingKubernetesRead
			response := requestOwnerConfiguration(ownerConfigurationAPI(t, replies), "dogu/example", "test-key")
			requireConfigurationError(t, response, http.StatusInternalServerError)
			require.NotContains(t, response.Body.String(), "RAW-SECRET-TEST-CANARY")
			require.NotContains(t, response.Body.String(), "AAEC/w==")
		})
	}
	require.NotContains(t, logs.String(), "RAW-SECRET-TEST-CANARY")
	require.NotContains(t, logs.String(), "AAEC/w==")
}

func TestOwnerConfigurationRejectsConflictingOwnership(t *testing.T) {
	for _, test := range []struct {
		name, path, reply string
	}{
		{"missing controller", secretPath + "/creds", `{"metadata":{"name":"creds"}}`},
		{"non-controller owner", secretPath + "/creds", strings.Replace(credentialSecret("creds", "associated", "uid-1", ""), `"controller":true`, `"controller":false`, 1)},
		{"different controller kind", secretPath + "/creds", strings.Replace(credentialSecret("creds", "associated", "uid-1", ""), "ServiceAccountRequest", "ServiceAccountProducer", 1)},
		{"old UID", secretPath + "/creds", credentialSecret("creds", "associated", "obsolete", "")},
		{"foreign controller", secretPath + "/creds", credentialSecret("creds", "another", "uid-1", "")},
		{"different controller group", secretPath + "/creds", strings.Replace(credentialSecret("creds", "associated", "uid-1", ""), "k8s.cloudogu.com/v2", "other.example/v2", 1)},
		{"contradictory credential label", secretPath + "/creds", credentialSecret("creds", "associated", "uid-1", `"k8s.cloudogu.com/component.name":"foreign"`)},
		{"two consumers", requestPath, requestList(credentialRequest("associated", "uid-1", "Dogu", "example", "creds"),
			credentialRequest("another", "uid-2", "Dogu", "someone-else", "creds"))},
		{"foreign credential through regular labels", requestPath, requestList(credentialRequest("associated", "uid-1", "Component", "another", "creds"))},
		{"missing request for labeled credential", requestPath, requestList()},
		{"request status points elsewhere", requestPath, requestList(credentialRequest("associated", "uid-1", "Dogu", "example", "different"))},
		{"contradictory ConfigMap labels", configMapPath, `{"items":[{"metadata":{"name":"config","labels":{"k8s.cloudogu.com/dogu.name":"example","k8s.cloudogu.com/component.name":"another"}}}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			replies := doguCredentialReplies()
			replies[test.path] = test.reply
			response := requestOwnerConfiguration(ownerConfigurationAPI(t, replies), "dogu/example", "test-key")
			requireConfigurationError(t, response, http.StatusConflict)
			require.NotContains(t, response.Body.String(), "AAEC/w==")
		})
	}
}

func doguCredentialReplies() map[string]string {
	secret := credentialSecret("creds", "associated", "uid-1", `"k8s.cloudogu.com/dogu.name":"example"`)
	return map[string]string{
		doguPath:                  v3Owner,
		configMapPath:             `{"items":[{"metadata":{"name":"config","labels":{"k8s.cloudogu.com/dogu.name":"example"}}}]}`,
		secretPath:                `{"items":[` + secret + `]}`,
		secretPath + "/creds":     secret,
		secretPath + "/different": kubernetesNotFound,
		requestPath:               requestList(credentialRequest("associated", "uid-1", "Dogu", "example", "creds")),
	}
}

func requireConfigurationError(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	require.Equal(t, status, response.Code, response.Body.String())
	require.Empty(t, response.Header().Get("Cache-Control"))
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Len(t, body, 2)
	require.Equal(t, strconv.Itoa(status), string(body["code"]))
	require.NotEmpty(t, body["message"])
}

func TestOwnerConfigurationRejectsResponseEncodingFailure(t *testing.T) {
	mux := ownerConfigurationAPI(t, doguCredentialReplies(), interceptor.Funcs{
		Get: func(ctx context.Context, reader client.WithWatch, key client.ObjectKey, object client.Object, opts ...client.GetOption) error {
			if err := reader.Get(ctx, key, object, opts...); err != nil {
				return err
			}
			if dogu, ok := object.(*doguv3.Dogu); ok {
				dogu.Spec.Values.Raw = []byte("RAW-SECRET-TEST-CANARY")
			}
			return nil
		},
	})
	response := requestOwnerConfiguration(mux, "dogu/example", "test-key")
	requireConfigurationError(t, response, http.StatusInternalServerError)
	require.NotContains(t, response.Body.String(), "RAW-SECRET-TEST-CANARY")
	require.NotContains(t, response.Body.String(), "AAEC/w==")
}

func TestOwnerConfigurationAcceptsCRNamesLongerThanLabelValues(t *testing.T) {
	name := strings.Repeat("a", 40) + "." + strings.Repeat("b", 40)
	longDoguPath := strings.TrimSuffix(doguPath, "example") + name
	dogu := strings.Replace(v3Owner, "example", name, 1)
	dogu = strings.Replace(dogu, `"doguApiVersion":"v3"`, `"doguApiVersion":"v3","values":{}`, 1)
	mux := ownerConfigurationAPI(t, map[string]string{
		longDoguPath: dogu,
		requestPath:  requestList(),
	})
	response := requestOwnerConfiguration(mux, "dogu/"+name, "test-key")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"resources":[],"doguValues":{"values":{}}}`, response.Body.String())
}

func TestOwnerConfigurationRejectsAmbiguousConsumer(t *testing.T) {
	replies := doguCredentialReplies()
	replies[secretPath] = `{"items":[]}`
	replies[requestPath] = requestList(credentialRequest("associated", "uid-1", "Unknown", "example", "creds"))
	response := requestOwnerConfiguration(ownerConfigurationAPI(t, replies), "dogu/example", "test-key")
	requireConfigurationError(t, response, http.StatusConflict)
}

func TestOwnerConfigurationPreservesMappedValuesWithoutCredentials(t *testing.T) {
	replies := doguCredentialReplies()
	replies[doguPath] = `{"apiVersion":"k8s.cloudogu.com/v3beta1","kind":"Dogu","metadata":{"name":"example"},"spec":{"doguApiVersion":"v3","mappedValues":{"log_level":"logging.level","empty":""}}}`
	replies[secretPath+"/creds"] = kubernetesNotFound
	response := requestOwnerConfiguration(ownerConfigurationAPI(t, replies), "dogu/example", "test-key")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"resources":[{"name":"config","kind":"ConfigMap","data":{},"binaryData":{}}],
		"doguValues":{"mappedValues":{"log_level":"logging.level","empty":""}}}`, response.Body.String())
}
