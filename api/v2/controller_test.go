package v2

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// testNamespace is the namespace the controller under test serves.
const testNamespace = "ecosystem"

// fakeDiscovery answers inventory queries with a fixed result. Discovery is
// tested in its own package; here it is the boundary of the API.
type fakeDiscovery struct {
	inventory discovery.Inventory
	err       error
}

func (f fakeDiscovery) Inventory(_ context.Context, namespace string, _ ...discovery.Category) (discovery.Inventory, error) {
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
	// crs are the Dogu and Component CRs in the cluster.
	crs []runtime.Object
}

func (f apiFixture) serve(t *testing.T, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, doguv3.AddToScheme(scheme))
	require.NoError(t, componentv1.AddToScheme(scheme))
	builder := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(f.crs...)
	controller := NewController(testNamespace, f.discovery, builder.Build())
	mux := http.NewServeMux()
	controller.Register(mux, func(next http.HandlerFunc) http.HandlerFunc { return next })
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(method, target, nil))
	return rr
}

func v3Dogu(name, version string, api doguv3.DoguApiVersion) *doguv3.Dogu {
	return &doguv3.Dogu{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec:       doguv3.DoguSpec{Name: "official/" + name, Version: version, DoguApiVersion: api},
	}
}

func component(name, version string) *componentv1.Component {
	c := &componentv1.Component{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace}}
	c.Spec.Version = version
	return c
}

func TestGetResources(t *testing.T) {
	t.Run("lists V2 dogus, V3 dogus and components with their versions", func(t *testing.T) {
		f := apiFixture{
			discovery: fakeDiscovery{inventory: discovery.Inventory{Owners: []discovery.Owner{
				{Type: discovery.OwnerDogu, Name: "nexus", Category: discovery.DoguV3},
				{Type: discovery.OwnerDogu, Name: "redmine", Category: discovery.DoguV2},
				{Type: discovery.OwnerComponent, Name: "k8s-lop-idp", Category: discovery.Component},
			}}},
			crs: []runtime.Object{
				v3Dogu("nexus", "3.96.4-2", doguv3.DoguApiVersionV3),
				v3Dogu("redmine", "6.0.6-1", doguv3.DoguApiVersionV2),
				component("k8s-lop-idp", "1.2.0"),
			},
		}

		rr := f.serve(t, http.MethodGet, "/v2/resources")

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.JSONEq(t, `[
			{"ownerType":"dogu","ownerName":"nexus","category":"doguv3","version":"3.96.4-2"},
			{"ownerType":"dogu","ownerName":"redmine","category":"doguv2","version":"6.0.6-1"},
			{"ownerType":"component","ownerName":"k8s-lop-idp","category":"component","version":"1.2.0"}
		]`, rr.Body.String())
	})

	t.Run("discovery conflict is reported as conflict", func(t *testing.T) {
		f := apiFixture{discovery: fakeDiscovery{err: fmt.Errorf("pvc data-db-3: %w", discovery.ErrMissingClaim)}}

		rr := f.serve(t, http.MethodGet, "/v2/resources")

		assert.Equal(t, http.StatusConflict, rr.Code)
	})
}

var nexus = discovery.Owner{Type: discovery.OwnerDogu, Name: "nexus", Category: discovery.DoguV3}

func nexusClaim(pvc string, workloads ...discovery.ClaimWorkload) discovery.Claim {
	return discovery.Claim{
		ClaimKey:  discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "nexus", PVCName: pvc},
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
			Claims: []discovery.Claim{{ClaimKey: discovery.ClaimKey{OwnerType: discovery.OwnerDogu, OwnerName: "redmine", PVCName: "redmine"}}},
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
