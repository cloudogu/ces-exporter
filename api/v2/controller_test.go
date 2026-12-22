package v2

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	cesdogu "github.com/cloudogu/ces-commons-lib/dogu"
	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/export"
	"github.com/cloudogu/ces-exporter/internal/exportendpoint"
	"github.com/cloudogu/cesapp-lib/core"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// testNamespace is the namespace the controller under test serves.
const testNamespace = "ecosystem"

// testTimeout limits how long a test waits for an export endpoint to answer.
const testTimeout = 100 * time.Millisecond

// fakeDiscovery answers inventory queries with a fixed result. Discovery is
// tested in its own package; here it is the boundary of the API.
type fakeDiscovery struct {
	inventory discovery.Inventory
	err       error
	reader    *discovery.Reader
}

func (f fakeDiscovery) Resources(ctx context.Context, namespace string, versions discovery.V2VersionRegistry) ([]discovery.Resource, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.reader.Resources(ctx, namespace, versions)
}

func (f fakeDiscovery) Inventory(_ context.Context, namespace string, _ ...discovery.QueryOption) (discovery.Inventory, error) {
	if namespace != testNamespace {
		return discovery.Inventory{}, nil
	}
	return f.inventory, f.err
}

// InventoryForOwner scopes the fixed inventory like Discovery does: only the
// requested owner and its claims, or an empty inventory if it is absent.
func (f fakeDiscovery) InventoryForOwner(_ context.Context, namespace string, ownerType discovery.OwnerType, ownerName string) (discovery.Inventory, error) {
	if namespace != testNamespace {
		return discovery.Inventory{}, nil
	}
	if f.err != nil {
		return discovery.Inventory{}, f.err
	}
	scoped := discovery.Inventory{}
	for _, owner := range f.inventory.Owners {
		if owner.Type == ownerType && owner.Name == ownerName {
			scoped.Owners = append(scoped.Owners, owner)
		}
	}
	if len(scoped.Owners) == 0 {
		return discovery.Inventory{}, nil
	}
	for _, claim := range f.inventory.Claims {
		if claim.OwnerType == ownerType && claim.OwnerName == ownerName {
			scoped.Claims = append(scoped.Claims, claim)
		}
	}
	return scoped, nil
}

func (f fakeDiscovery) ResolvePod(context.Context, *corev1.Pod, ...discovery.Category) (discovery.PodSelection, error) {
	panic("not used by the API")
}

// apiFixture builds the routes of the controller on a plain ServeMux.
type apiFixture struct {
	discovery fakeDiscovery
	versions  discovery.V2VersionRegistry
	// crs are the Dogu and Component CRs in the cluster.
	crs []runtime.Object
	// noService leaves the exporter Service out of the cluster.
	noService bool
	// sidecars are the endpoint IDs whose sidecars run and announce their ID in
	// the SSH banner.
	sidecars []string
	// gateway replaces how the in-cluster gateway answers for the endpoint ID
	// that the exporter Service currently selects.
	gateway func(selected string) (string, error)
	// concurrentSwitch lets another request switch the exporter Service right
	// after this request read it.
	concurrentSwitch string
}

// apiServer serves the routes of one fixture against one cluster, so that
// consecutive requests see the changes of earlier ones.
type apiServer struct {
	mux     *http.ServeMux
	cluster client.Client
}

// start builds the cluster and the routes of the fixture.
func (f apiFixture) start(t *testing.T) apiServer {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, doguv3.AddToScheme(scheme))
	require.NoError(t, componentv1.AddToScheme(scheme))
	require.NoError(t, appsv1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	objects := slices.Clone(f.crs)
	if !f.noService {
		objects = append(objects, exporterService())
	}
	builder := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...)
	if f.concurrentSwitch != "" {
		switched := false
		builder = builder.WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if err := c.Get(ctx, key, obj, opts...); err != nil {
					return err
				}
				service, ok := obj.(*corev1.Service)
				if !ok || switched {
					return nil
				}
				switched = true
				other := service.DeepCopy()
				other.Spec.Selector = map[string]string{exportendpoint.LabelKey: f.concurrentSwitch}
				return c.Update(ctx, other)
			},
		})
	}
	cluster := builder.Build()
	f.discovery.reader = discovery.New(cluster)
	server := apiServer{cluster: cluster}
	gateway := f.gateway
	if gateway == nil {
		gateway = f.sidecarBanner
	}
	readBanner := func(string) (string, error) {
		return gateway(server.selector(t)[exportendpoint.LabelKey])
	}
	selector := export.NewEndpointSwitch(testNamespace, cluster, export.WithBannerReader(readBanner), export.WithBackoff(time.Millisecond, 5*time.Millisecond, testTimeout))
	controller := NewController(testNamespace, f.discovery, f.versions, nil, selector, nil)
	server.mux = http.NewServeMux()
	controller.Register(server.mux, func(next http.HandlerFunc) http.HandlerFunc { return next })
	return server
}

// sidecarBanner answers like the gateway in front of the fixture's sidecars:
// the selected sidecar announces its endpoint ID; without one, nothing answers.
func (f apiFixture) sidecarBanner(selected string) (string, error) {
	if !slices.Contains(f.sidecars, selected) {
		return "", errors.New("connection refused")
	}
	return sshBanner(selected), nil
}

// sshBanner is the banner of a sidecar whose DOGU_NAME is announce.
func sshBanner(announce string) string {
	return "SSH-2.0-OpenSSH_10.0 " + announce + "\r\n"
}

// serve sends one request to the routes.
func (s apiServer) serve(method, target string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.mux.ServeHTTP(rr, httptest.NewRequest(method, target, nil))
	return rr
}

// serve sends one request to a freshly started fixture.
func (f apiFixture) serve(t *testing.T, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	return f.start(t).serve(method, target)
}

func v3Dogu(name, version string, api doguv3.DoguApiVersion) *doguv3.Dogu {
	return &doguv3.Dogu{
		Name: name, Namespace: testNamespace,
		Spec:   doguv3.DoguSpec{Name: name, DoguNamespace: "official", Version: version, DoguApiVersion: api},
		Status: doguv3.DoguStatus{InstalledVersion: "1.0.0"},
	}
}

func component(name, version string) *componentv1.Component {
	c := &componentv1.Component{Name: name, Namespace: testNamespace}
	c.Spec.Version = "9.0.0"
	c.Status.InstalledVersion = version
	return c
}

type testRegistry []cesdogu.SimpleNameVersion

func (r testRegistry) GetCurrentOfAll(context.Context) ([]cesdogu.SimpleNameVersion, error) {
	return r, nil
}

func TestGetResources(t *testing.T) {
	t.Run("lists V2 dogus, V3 dogus and components with their versions", func(t *testing.T) {
		version, err := core.ParseVersion("6.0.5-1")
		require.NoError(t, err)
		f := apiFixture{
			discovery: fakeDiscovery{inventory: discovery.Inventory{Claims: []discovery.Claim{
				{ClaimKey: discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "nexus", PVCName: "data"}, CapacityBytes: 21474836480},
				{ClaimKey: discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "nexus", PVCName: "logs"}},
			}}},
			versions: testRegistry{cesdogu.NewSimpleNameVersion("redmine", version)},
			crs: []runtime.Object{
				v3Dogu("nexus", "3.96.4-2", doguv3.DoguApiVersionV3),
				v3Dogu("empty", "1.2.3", doguv3.DoguApiVersionV3),
				v3Dogu("redmine", "6.0.6-1", ""),
				component("k8s-lop-idp", "1.2.0"),
				&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "nexus", Namespace: testNamespace, Labels: map[string]string{doguv3.DoguLabelName: "nexus"}}},
				&appsv1.StatefulSet{
					ObjectMeta: metav1.ObjectMeta{Name: "nexus-db", Namespace: testNamespace, Labels: map[string]string{doguv3.DoguLabelName: "nexus"}},
					Spec:       appsv1.StatefulSetSpec{Replicas: ptr.To[int32](0)},
				},
				&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "nexus-agent", Namespace: testNamespace, Labels: map[string]string{doguv3.DoguLabelName: "nexus"}}},
			},
		}

		rr := f.serve(t, http.MethodGet, "/v2/resources")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.JSONEq(t, `[
			{"pvcs":[],"ownerType":"component","ownerName":"k8s-lop-idp","category":"component","version":"1.2.0"},
			{"pvcs":[],"ownerType":"dogu","ownerName":"redmine","category":"doguv2","version":"6.0.5-1","doguName":"official/redmine"},
			{"pvcs":[],"ownerType":"dogu","ownerName":"empty","category":"doguv3","version":"1.2.3","doguName":"empty","workloads":[]},
			{"pvcs":[{"pvcName":"data","capacityBytes":21474836480},{"pvcName":"logs"}],"ownerType":"dogu","ownerName":"nexus","category":"doguv3","version":"3.96.4-2","doguName":"nexus","workloads":[
				{"kind":"Deployment","name":"nexus","desiredReplicas":1},
				{"kind":"StatefulSet","name":"nexus-db","desiredReplicas":0}
			]}
		]`, rr.Body.String())
	})

	t.Run("discovery conflict is reported as conflict", func(t *testing.T) {
		f := apiFixture{crs: []runtime.Object{
			v3Dogu("nexus", "3.96.4-2", doguv3.DoguApiVersionV3),
			&doguv3.Dogu{Name: "another", Namespace: testNamespace, Spec: doguv3.DoguSpec{Name: "nexus", Version: "1.0.0", DoguApiVersion: doguv3.DoguApiVersionV3}},
		}}

		rr := f.serve(t, http.MethodGet, "/v2/resources")

		assert.Equal(t, http.StatusConflict, rr.Code)
		assert.Contains(t, rr.Body.String(), "nexus")
	})
}

var nexus = discovery.Owner{Type: discovery.OwnerDogu, Name: "nexus", Category: discovery.DoguV3}

func nexusClaim(pvc string, workloads ...discovery.ClaimWorkload) discovery.Claim {
	return discovery.Claim{
		OwnerType: discovery.OwnerDogu, OwnerName: "nexus", PVCName: pvc,
		Workloads: workloads,
	}
}

// statefulSet references a claim from a StatefulSet. A nil ordinal models an
// explicit mount instead of a claim template.
func statefulSet(name string, ordinal *int32) discovery.ClaimWorkload {
	return discovery.ClaimWorkload{Workload: discovery.ResourceRef{Kind: "StatefulSet", Name: name}, Ordinal: ordinal}
}

func deployment(name string) discovery.ClaimWorkload {
	return discovery.ClaimWorkload{Workload: discovery.ResourceRef{Kind: "Deployment", Name: name}}
}

func TestGetOwnerExports(t *testing.T) {
	t.Run("lists one entry per claim with the endpoint of its source pod", func(t *testing.T) {
		f := apiFixture{discovery: fakeDiscovery{inventory: discovery.Inventory{
			Owners: []discovery.Owner{nexus},
			Claims: []discovery.Claim{
				nexusClaim("data-nexus-0", statefulSet("nexus", ptr.To[int32](0))),
				nexusClaim("data-nexus-1", statefulSet("nexus", ptr.To[int32](1))),
				nexusClaim("data-nexus-postgresql-0", statefulSet("nexus-postgresql", ptr.To[int32](0))),
				// explicitly mounted claim of a StatefulSet: exported by replica 0
				nexusClaim("nexus-blobs", statefulSet("nexus", nil)),
				// all replicas of a Deployment share one endpoint
				nexusClaim("nexus-search", deployment("nexus-search")),
			},
		}}}

		rr := f.serve(t, http.MethodGet, "/v2/export/dogu/nexus")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.JSONEq(t, `[
			{"ownerType":"dogu","ownerName":"nexus","pvcName":"data-nexus-0","workload":{"kind":"StatefulSet","name":"nexus"},"ordinal":0,"endpointId":"statefulset.nexus.0","sourcePath":"/export/data-nexus-0"},
			{"ownerType":"dogu","ownerName":"nexus","pvcName":"data-nexus-1","workload":{"kind":"StatefulSet","name":"nexus"},"ordinal":1,"endpointId":"statefulset.nexus.1","sourcePath":"/export/data-nexus-1"},
			{"ownerType":"dogu","ownerName":"nexus","pvcName":"data-nexus-postgresql-0","workload":{"kind":"StatefulSet","name":"nexus-postgresql"},"ordinal":0,"endpointId":"statefulset.nexus-postgresql.0","sourcePath":"/export/data-nexus-postgresql-0"},
			{"ownerType":"dogu","ownerName":"nexus","pvcName":"nexus-blobs","workload":{"kind":"StatefulSet","name":"nexus"},"ordinal":0,"endpointId":"statefulset.nexus.0","sourcePath":"/export/nexus-blobs"},
			{"ownerType":"dogu","ownerName":"nexus","pvcName":"nexus-search","workload":{"kind":"Deployment","name":"nexus-search"},"endpointId":"deployment.nexus-search","sourcePath":"/export/nexus-search"}
		]`, rr.Body.String())
	})

	t.Run("claim used by several workloads appears once with the first workload by kind and name", func(t *testing.T) {
		f := apiFixture{discovery: fakeDiscovery{inventory: discovery.Inventory{
			Owners: []discovery.Owner{nexus},
			Claims: []discovery.Claim{
				nexusClaim("nexus-shared", statefulSet("nexus", nil), deployment("nexus-worker"), deployment("nexus-api")),
			},
		}}}

		rr := f.serve(t, http.MethodGet, "/v2/export/dogu/nexus")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.JSONEq(t, `[
			{"ownerType":"dogu","ownerName":"nexus","pvcName":"nexus-shared","workload":{"kind":"Deployment","name":"nexus-api"},"endpointId":"deployment.nexus-api","sourcePath":"/export/nexus-shared"}
		]`, rr.Body.String())
	})

	t.Run("claim without a source workload is a conflict", func(t *testing.T) {
		f := apiFixture{discovery: fakeDiscovery{inventory: discovery.Inventory{
			Owners: []discovery.Owner{{Type: discovery.OwnerDogu, Name: "redmine", Category: discovery.DoguV2}},
			Claims: []discovery.Claim{{OwnerType: discovery.OwnerDogu, OwnerName: "redmine", PVCName: "redmine"}},
		}}}

		rr := f.serve(t, http.MethodGet, "/v2/export/dogu/redmine")

		assert.Equal(t, http.StatusConflict, rr.Code)
		assert.Contains(t, rr.Body.String(), `no workload exports PVC \"redmine\"`)
	})

	t.Run("ambiguous or missing claims found by discovery are a conflict", func(t *testing.T) {
		for _, cause := range []error{discovery.ErrMissingClaim, discovery.ErrConflictingOwnership, discovery.ErrUnsupportedBlockPVC} {
			f := apiFixture{discovery: fakeDiscovery{err: fmt.Errorf("claim data-db-3: %w", cause)}}

			rr := f.serve(t, http.MethodGet, "/v2/export/dogu/nexus")

			assert.Equal(t, http.StatusConflict, rr.Code, cause.Error())
			assert.Contains(t, rr.Body.String(), cause.Error())
		}
	})

	t.Run("other discovery failures are internal errors", func(t *testing.T) {
		f := apiFixture{discovery: fakeDiscovery{err: errors.New("list pods: connection refused")}}

		rr := f.serve(t, http.MethodGet, "/v2/export/dogu/nexus")

		assert.Equal(t, http.StatusInternalServerError, rr.Code)
	})

	t.Run("unknown owner type is a bad request", func(t *testing.T) {
		f := apiFixture{discovery: fakeDiscovery{inventory: discovery.Inventory{Owners: []discovery.Owner{nexus}}}}

		rr := f.serve(t, http.MethodGet, "/v2/export/helmchart/nexus")

		assert.Equal(t, http.StatusBadRequest, rr.Code)
	})

	t.Run("owner missing from the inventory is not found", func(t *testing.T) {
		f := apiFixture{discovery: fakeDiscovery{inventory: discovery.Inventory{Owners: []discovery.Owner{nexus}}}}

		rr := f.serve(t, http.MethodGet, "/v2/export/component/nexus")

		assert.Equal(t, http.StatusNotFound, rr.Code)
	})

	t.Run("owner without claims has an empty list", func(t *testing.T) {
		f := apiFixture{discovery: fakeDiscovery{inventory: discovery.Inventory{
			Owners: []discovery.Owner{nexus, {Type: discovery.OwnerComponent, Name: "nexus", Category: discovery.Component}},
			Claims: []discovery.Claim{nexusClaim("data-nexus-0", statefulSet("nexus", ptr.To[int32](0)))},
		}}}

		rr := f.serve(t, http.MethodGet, "/v2/export/component/nexus")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.JSONEq(t, `[]`, rr.Body.String())
	})
}

type exportModeReaderFunc func(context.Context) (export.ModeStatus, error)

func (f exportModeReaderFunc) Status(ctx context.Context, _ []string) (export.ModeStatus, error) {
	return f(ctx)
}

func TestGetExportMode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   export.ModeStatus
		err      error
		wantCode int
		wantJSON string
	}{
		{name: "active", status: export.ModeStatus{State: export.ModeActive}, wantCode: http.StatusOK, wantJSON: `{"state":"active"}`},
		{name: "inactive", status: export.ModeStatus{State: export.ModeInactive, Reason: "Pod is starting"}, wantCode: http.StatusOK, wantJSON: `{"state":"inactive","reason":"Pod is starting"}`},
		{name: "readiness check fails", err: errors.New("list Pods forbidden"), wantCode: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := exportModeReaderFunc(func(ctx context.Context) (export.ModeStatus, error) {
				require.Equal(t, t.Context(), ctx)
				return tc.status, tc.err
			})
			mux := http.NewServeMux()
			NewController(testNamespace, nil, nil, reader, nil, nil).Register(mux, func(next http.HandlerFunc) http.HandlerFunc { return next })
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v2/export/mode", nil))
			require.Equal(t, tc.wantCode, recorder.Code)
			if tc.wantJSON != "" {
				require.JSONEq(t, tc.wantJSON, recorder.Body.String())
			}
		})
	}
}

// exporterService is the Service in front of the exporter sidecars, selecting
// no Pod as the Helm chart creates it.
func exporterService() *corev1.Service {
	return &corev1.Service{
		Namespace: testNamespace, Name: "ces-exporter-dogu-exporter",
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{exportendpoint.LabelKey: "none"},
			Ports:    []corev1.ServicePort{{Name: "7022", Port: 7022}},
		},
	}
}

func TestSelectExportEndpoint(t *testing.T) {
	nexusInventory := discovery.Inventory{
		Owners: []discovery.Owner{nexus},
		Claims: []discovery.Claim{
			nexusClaim("data-nexus-0", statefulSet("nexus", ptr.To[int32](0))),
			nexusClaim("data-nexus-1", statefulSet("nexus", ptr.To[int32](1))),
			nexusClaim("nexus-blobs", statefulSet("nexus", nil)),
			nexusClaim("data-nexus-postgresql-0", statefulSet("nexus-postgresql", ptr.To[int32](0))),
			nexusClaim("nexus-search", deployment("nexus-search")),
		},
	}

	t.Run("switches the exporter Service to the source Pod of each requested endpoint", func(t *testing.T) {
		server := apiFixture{
			discovery: fakeDiscovery{inventory: nexusInventory},
			sidecars:  []string{"statefulset.nexus.0", "statefulset.nexus-postgresql.0", "deployment.nexus-search"},
		}.start(t)

		rr := server.serve(http.MethodPost, "/v2/export/dogu/nexus/statefulset.nexus.0")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.JSONEq(t, `{"ownerType":"dogu","ownerName":"nexus","endpointId":"statefulset.nexus.0","exporterPort":7022,"pvcs":[
			{"pvcName":"data-nexus-0","sourcePath":"/export/data-nexus-0"},
			{"pvcName":"nexus-blobs","sourcePath":"/export/nexus-blobs"}
		]}`, rr.Body.String())
		assert.Equal(t, map[string]string{"k8s.cloudogu.com/exporter-endpoint": "statefulset.nexus.0"}, server.selector(t))

		rr = server.serve(http.MethodPost, "/v2/export/dogu/nexus/statefulset.nexus-postgresql.0")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.JSONEq(t, `{"ownerType":"dogu","ownerName":"nexus","endpointId":"statefulset.nexus-postgresql.0","exporterPort":7022,"pvcs":[
			{"pvcName":"data-nexus-postgresql-0","sourcePath":"/export/data-nexus-postgresql-0"}
		]}`, rr.Body.String())
		assert.Equal(t, map[string]string{"k8s.cloudogu.com/exporter-endpoint": "statefulset.nexus-postgresql.0"}, server.selector(t))

		rr = server.serve(http.MethodPost, "/v2/export/dogu/nexus/deployment.nexus-search")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.JSONEq(t, `{"ownerType":"dogu","ownerName":"nexus","endpointId":"deployment.nexus-search","exporterPort":7022,"pvcs":[
			{"pvcName":"nexus-search","sourcePath":"/export/nexus-search"}
		]}`, rr.Body.String())
	})

	t.Run("endpoint that is unknown or belongs to another owner is not found and leaves the Service unchanged", func(t *testing.T) {
		inventory := nexusInventory
		inventory.Owners = append(slices.Clone(inventory.Owners), discovery.Owner{Type: discovery.OwnerDogu, Name: "redmine", Category: discovery.DoguV2})
		inventory.Claims = append(slices.Clone(inventory.Claims), discovery.Claim{
			OwnerType: discovery.OwnerDogu, OwnerName: "redmine", PVCName: "redmine-data",
			Workloads: []discovery.ClaimWorkload{deployment("redmine")},
		})
		server := apiFixture{discovery: fakeDiscovery{inventory: inventory}, sidecars: []string{"deployment.redmine"}}.start(t)

		for _, target := range []string{"/v2/export/dogu/nexus/statefulset.nexus.7", "/v2/export/dogu/nexus/deployment.redmine"} {
			rr := server.serve(http.MethodPost, target)

			assert.Equal(t, http.StatusNotFound, rr.Code, target)
			assert.Contains(t, rr.Body.String(), "is no export endpoint of dogu", target)
		}
		assert.Equal(t, map[string]string{exportendpoint.LabelKey: "none"}, server.selector(t))
	})

	t.Run("source Pod whose sidecar never answers times out as unavailable", func(t *testing.T) {
		tries := 0
		server := apiFixture{
			discovery: fakeDiscovery{inventory: nexusInventory},
			gateway: func(string) (string, error) {
				tries++
				return "", errors.New("i/o timeout")
			},
		}.start(t)

		rr := server.serve(http.MethodPost, "/v2/export/dogu/nexus/statefulset.nexus.0")

		assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
		assert.Contains(t, rr.Body.String(), "within 100ms: read SSH banner: i/o timeout")
		assert.NotContains(t, rr.Body.String(), "exporterPort")
		assert.Greater(t, tries, 1, "checks again until the timeout")
	})

	t.Run("connection is returned once the requested endpoint answers instead of the previous one", func(t *testing.T) {
		tries := 0
		server := apiFixture{
			discovery: fakeDiscovery{inventory: nexusInventory},
			// the gateway keeps routing to the previous source Pod for a while
			gateway: func(selected string) (string, error) {
				tries++
				if tries < 3 {
					return sshBanner("statefulset.nexus.0"), nil
				}
				return sshBanner(selected), nil
			},
		}.start(t)

		rr := server.serve(http.MethodPost, "/v2/export/dogu/nexus/statefulset.nexus-postgresql.0")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), `"exporterPort":7022`)
		assert.Equal(t, 3, tries)
	})

	t.Run("foreign sidecar behind the Service is unavailable", func(t *testing.T) {
		server := apiFixture{
			discovery: fakeDiscovery{inventory: nexusInventory},
			gateway:   func(string) (string, error) { return sshBanner("statefulset.nexus.0"), nil },
		}.start(t)

		rr := server.serve(http.MethodPost, "/v2/export/dogu/nexus/statefulset.nexus-postgresql.0")

		assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
		assert.Contains(t, rr.Body.String(), `answered as \"statefulset.nexus.0\"`)
		assert.NotContains(t, rr.Body.String(), "exporterPort")
	})

	t.Run("banner must name the endpoint exactly", func(t *testing.T) {
		for _, banner := range []string{
			sshBanner("statefulset.nexus.10"),
			"SSH-2.0-OpenSSH_10.0\r\n",
			"SSH-2.0-OpenSSH_10.0 xstatefulset.nexus.1\r\n",
			"HTTP/1.1 400 Bad Request\r\n",
		} {
			server := apiFixture{
				discovery: fakeDiscovery{inventory: nexusInventory},
				gateway:   func(string) (string, error) { return banner, nil },
			}.start(t)

			rr := server.serve(http.MethodPost, "/v2/export/dogu/nexus/statefulset.nexus.1")

			assert.Equal(t, http.StatusServiceUnavailable, rr.Code, banner)
		}
	})

	t.Run("last of two concurrent switches wins without a conflict", func(t *testing.T) {
		server := apiFixture{
			discovery:        fakeDiscovery{inventory: nexusInventory},
			sidecars:         []string{"statefulset.nexus.0"},
			concurrentSwitch: "statefulset.nexus-postgresql.0",
		}.start(t)

		rr := server.serve(http.MethodPost, "/v2/export/dogu/nexus/statefulset.nexus.0")

		assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, map[string]string{"k8s.cloudogu.com/exporter-endpoint": "statefulset.nexus.0"}, server.selector(t))
	})

	t.Run("missing exporter Service is an internal error", func(t *testing.T) {
		server := apiFixture{discovery: fakeDiscovery{inventory: nexusInventory}, noService: true, sidecars: []string{"statefulset.nexus.0"}}.start(t)

		rr := server.serve(http.MethodPost, "/v2/export/dogu/nexus/statefulset.nexus.0")

		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		assert.Contains(t, rr.Body.String(), `get Service \"ces-exporter-dogu-exporter\"`)
	})
}

// selector reads the current selector of the exporter Service.
func (s apiServer) selector(t *testing.T) map[string]string {
	t.Helper()
	var service corev1.Service
	require.NoError(t, s.cluster.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "ces-exporter-dogu-exporter"}, &service))
	return service.Spec.Selector
}

func TestResourcesWithClaimDiscovery(t *testing.T) {
	modern := v3Dogu("nexus", "1.2.3", doguv3.DoguApiVersionV3)
	modern.Status.VolumeStatus = []doguv3.VolumeStatus{{ClaimName: "data"}}
	excluded := v3Dogu("skip", "1.2.3", doguv3.DoguApiVersionV3)
	excluded.Status.VolumeStatus = []doguv3.VolumeStatus{{ClaimName: "missing"}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: testNamespace}}
	pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("20Gi")}
	server := apiFixture{crs: []runtime.Object{modern, excluded, pvc}}.start(t)
	controller := NewController(testNamespace, discovery.New(server.cluster), nil, nil, nil, nil)
	request := func(url string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		controller.GetResources(rr, httptest.NewRequest(http.MethodGet, url, nil))
		return rr
	}
	conflict := request("/v2/resources")
	require.Equal(t, http.StatusConflict, conflict.Code)
	require.Contains(t, conflict.Body.String(), "missing")
	rr := request("/v2/resources?excludeDogu=official%2Fskip")
	require.Equal(t, http.StatusOK, rr.Code)
	require.JSONEq(t, `[
 {"ownerType":"dogu","ownerName":"nexus","category":"doguv3","version":"1.2.3","doguName":"nexus","workloads":[],"pvcs":[{"pvcName":"data","capacityBytes":21474836480}]},
 {"ownerType":"dogu","ownerName":"skip","category":"doguv3","version":"1.2.3","doguName":"skip","workloads":[],"pvcs":[]}
 ]`, rr.Body.String())
}
