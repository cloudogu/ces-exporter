package export

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/internal/exportendpoint"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// mnNamespace is the namespace the Multinode provider under test serves.
const mnNamespace = "ecosystem"

// ownerInventory answers Discovery queries from fixed owners and claims,
// scoped by category and owner like Discovery.
type ownerInventory struct {
	discovery.Discovery
	owners []discovery.Owner
	claims []discovery.Claim
}

// Inventory selects all owners with their claims. Options are opaque outside of
// discovery, so any option selects the V2 dogus, the only selection the provider makes.
func (d ownerInventory) Inventory(_ context.Context, _ string, opts ...discovery.QueryOption) (discovery.Inventory, error) {
	var inventory discovery.Inventory
	for _, owner := range d.owners {
		if len(opts) == 0 || owner.Category == discovery.DoguV2 {
			inventory.Owners = append(inventory.Owners, owner)
			inventory.Claims = append(inventory.Claims, d.claimsOf(owner)...)
		}
	}
	return inventory, nil
}

// InventoryForOwner selects one owner with its claims, or nothing if it is absent.
func (d ownerInventory) InventoryForOwner(_ context.Context, _ string, ownerType discovery.OwnerType, ownerName string) (discovery.Inventory, error) {
	for _, owner := range d.owners {
		if owner.Type == ownerType && owner.Name == ownerName {
			return discovery.Inventory{Owners: []discovery.Owner{owner}, Claims: d.claimsOf(owner)}, nil
		}
	}
	return discovery.Inventory{}, nil
}

// claimsOf selects the claims of one owner.
func (d ownerInventory) claimsOf(owner discovery.Owner) []discovery.Claim {
	var claims []discovery.Claim
	for _, claim := range d.claims {
		if claim.OwnerType == owner.Type && claim.OwnerName == owner.Name {
			claims = append(claims, claim)
		}
	}
	return claims
}

// fixedModeStatus answers the readiness check with a fixed result.
type fixedModeStatus struct {
	status ModeStatus
	err    error
}

// Status returns the fixed readiness result.
func (m fixedModeStatus) Status(context.Context, []string) (ModeStatus, error) {
	return m.status, m.err
}

var (
	redmine = discovery.Owner{Type: discovery.OwnerDogu, Name: "redmine", Category: discovery.DoguV2}
	nexus   = discovery.Owner{Type: discovery.OwnerDogu, Name: "nexus", Category: discovery.DoguV3}
	idp     = discovery.Owner{Type: discovery.OwnerComponent, Name: "k8s-lop-idp", Category: discovery.Component}
)

// claimOfWorkload is a claim of owner that one workload uses.
func claimOfWorkload(owner discovery.Owner, pvc, kind, workload string, ordinal *int32) discovery.Claim {
	return discovery.Claim{
		ClaimKey:  discovery.ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: pvc},
		Workloads: []discovery.ClaimWorkload{{Workload: discovery.ResourceRef{Kind: kind, Name: workload}, Ordinal: ordinal}},
	}
}

// mnFixture serves the v1 export routes of a Multinode instance.
type mnFixture struct {
	owners []discovery.Owner
	claims []discovery.Claim
	mode   fixedModeStatus
	// selected is the endpoint ID the exporter Service selects at start; empty
	// keeps the initial selector of the Helm chart.
	selected string
	// sidecars are the endpoint IDs whose sidecars run and announce their ID in
	// the SSH banner.
	sidecars []string
}

// mnServer serves the routes of one fixture against one cluster.
type mnServer struct {
	mux     *http.ServeMux
	cluster client.Client
}

// start builds the cluster and registers the v1 export routes like the server.
func (f mnFixture) start(t *testing.T) mnServer {
	t.Helper()
	selected := f.selected
	if selected == "" {
		selected = "none"
	}
	service := &corev1.Service{
		Namespace: mnNamespace, Name: cesDoguExporter,
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{exportendpoint.LabelKey: selected},
			Ports:    []corev1.ServicePort{{Name: "7022", Port: 7022}},
		},
	}
	cluster := fake.NewClientBuilder().WithObjects(service).Build()
	server := mnServer{cluster: cluster}
	gateway := func(string) (string, error) {
		selected := server.selector(t)[exportendpoint.LabelKey]
		if !slices.Contains(f.sidecars, selected) {
			return "", errors.New("connection refused")
		}
		return "SSH-2.0-OpenSSH_10.0 " + selected + "\r\n", nil
	}
	endpoints := NewEndpointSwitch(mnNamespace, cluster, WithBannerReader(gateway), WithBackoff(time.Millisecond, 5*time.Millisecond, 100*time.Millisecond))
	provider := NewMultinodeExportModeProvider(mnNamespace, ownerInventory{owners: f.owners, claims: f.claims}, cluster, f.mode, endpoints)
	controller := NewController(provider)
	server.mux = http.NewServeMux()
	server.mux.HandleFunc("GET /export/dogu", controller.GetExportDogu)
	server.mux.HandleFunc("POST /export/dogu/{doguName}", controller.SetExportDogu)
	server.mux.HandleFunc("GET /export/mode", controller.GetExportMode)
	return server
}

// serve sends one request to the routes.
func (s mnServer) serve(method, target string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.mux.ServeHTTP(rr, httptest.NewRequest(method, target, nil))
	return rr
}

// selector reads the current selector of the exporter Service.
func (s mnServer) selector(t *testing.T) map[string]string {
	t.Helper()
	var service corev1.Service
	require.NoError(t, s.cluster.Get(t.Context(), client.ObjectKey{Namespace: mnNamespace, Name: cesDoguExporter}, &service))
	return service.Spec.Selector
}

func TestMultinodeGetExportMode(t *testing.T) {
	t.Run("is active exactly when the readiness check reports active", func(t *testing.T) {
		for state, body := range map[ModeState]string{ModeActive: `{"isActive":true}`, ModeInactive: `{"isActive":false,"reason":"any"}`} {
			server := mnFixture{mode: fixedModeStatus{status: ModeStatus{State: state, Reason: "any"}}}.start(t)

			rr := server.serve(http.MethodGet, "/export/mode")

			assert.Equal(t, http.StatusOK, rr.Code, state)
			assert.JSONEq(t, body, rr.Body.String(), state)
		}
	})

	t.Run("failing readiness check is an internal error", func(t *testing.T) {
		server := mnFixture{mode: fixedModeStatus{err: errors.New("list Pods: forbidden")}}.start(t)

		rr := server.serve(http.MethodGet, "/export/mode")

		assert.Equal(t, http.StatusInternalServerError, rr.Code)
	})
}

// TestMultinodeGetExportModeExcludesDogus covers the exclusion from the request
// down to Discovery: a missing PVC of an excluded dogu does not block the mode.
func TestMultinodeGetExportModeExcludesDogus(t *testing.T) {
	require.NoError(t, doguv3.AddToScheme(scheme.Scheme))
	require.NoError(t, componentv1.AddToScheme(scheme.Scheme))
	broken := &doguv3.Dogu{ObjectMeta: metav1.ObjectMeta{Namespace: mnNamespace, Name: "broken"}}
	broken.Spec.Name = "official/broken"
	broken.Spec.DoguApiVersion = doguv3.DoguApiVersionV3
	broken.Status.VolumeStatus = []doguv3.VolumeStatus{{ClaimName: "missing"}}
	config := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: mnNamespace, Name: "ces-exporter-webhook-config"},
		Data:       map[string]string{"exportMode": "true"},
	}
	cluster := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(broken, config).Build()
	discover := discovery.New(cluster)
	provider := NewMultinodeExportModeProvider(mnNamespace, discover, cluster, NewModeCheck(mnNamespace, discover, cluster), nil)
	server := mnServer{mux: http.NewServeMux(), cluster: cluster}
	server.mux.HandleFunc("GET /export/mode", NewController(provider).GetExportMode)

	rr := server.serve(http.MethodGet, "/export/mode")
	assert.Contains(t, rr.Body.String(), `"isActive":false`)

	rr = server.serve(http.MethodGet, "/export/mode?excludeDogu=other&excludeDogu=official%2Fbroken")
	assert.JSONEq(t, `{"isActive":true}`, rr.Body.String())
}

func TestMultinodeSetExportDogu(t *testing.T) {
	owners := []discovery.Owner{redmine, nexus, idp}
	claims := []discovery.Claim{
		claimOfWorkload(redmine, "redmine", "Deployment", "redmine", nil),
		claimOfWorkload(nexus, "data-nexus-0", "StatefulSet", "nexus", ptr.To[int32](0)),
	}

	t.Run("switches the exporter Service to the endpoint of the V2 dogu", func(t *testing.T) {
		server := mnFixture{owners: owners, claims: claims, sidecars: []string{"deployment.redmine"}}.start(t)

		rr := server.serve(http.MethodPost, "/export/dogu/redmine")

		assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.JSONEq(t, `{"dogu":"redmine","volumePath":"/export/redmine","exporterPort":7022}`, rr.Body.String())
		assert.Equal(t, map[string]string{exportendpoint.LabelKey: "deployment.redmine"}, server.selector(t))
	})

	t.Run("dogu that cannot be exported through the first API generation is an error", func(t *testing.T) {
		twoEndpoints := append(slices.Clone(claims), claimOfWorkload(redmine, "redmine-cache", "StatefulSet", "redmine-cache", ptr.To[int32](0)))
		for _, tc := range []struct {
			name    string
			claims  []discovery.Claim
			target  string
			message string
		}{
			{"unknown dogu", claims, "/export/dogu/unknown", `dogu \"unknown\" is not a migration source`},
			{"V3 dogu", claims, "/export/dogu/nexus", `dogu \"nexus\" is a V3 dogu, export it through the v2 API`},
			{"component", claims, "/export/dogu/k8s-lop-idp", `dogu \"k8s-lop-idp\" is not a migration source`},
			{"V2 dogu without PVC", nil, "/export/dogu/redmine", `dogu \"redmine\" has 0 export endpoints, expected exactly one`},
			{"V2 dogu with several endpoints", twoEndpoints, "/export/dogu/redmine", `dogu \"redmine\" has 2 export endpoints, expected exactly one`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := mnFixture{owners: owners, claims: tc.claims, sidecars: []string{"deployment.redmine"}}.start(t)

				rr := server.serve(http.MethodPost, tc.target)

				assert.Equal(t, http.StatusInternalServerError, rr.Code)
				assert.Contains(t, rr.Body.String(), tc.message)
				assert.Equal(t, map[string]string{exportendpoint.LabelKey: "none"}, server.selector(t))
			})
		}
	})

	t.Run("sidecar that does not answer is an error", func(t *testing.T) {
		server := mnFixture{owners: owners, claims: claims}.start(t)

		rr := server.serve(http.MethodPost, "/export/dogu/redmine")

		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		assert.Contains(t, rr.Body.String(), "export endpoint is not ready")
		assert.NotContains(t, rr.Body.String(), "exporterPort")
	})
}

func TestMultinodeGetExportDogu(t *testing.T) {
	owners := []discovery.Owner{redmine, nexus, idp}
	claims := []discovery.Claim{
		claimOfWorkload(redmine, "redmine", "Deployment", "redmine", nil),
		claimOfWorkload(nexus, "data-nexus-0", "StatefulSet", "nexus", ptr.To[int32](0)),
		claimOfWorkload(idp, "idp-db", "StatefulSet", "idp-db", ptr.To[int32](0)),
	}

	t.Run("returns the V2 dogu the exporter Service is switched to", func(t *testing.T) {
		server := mnFixture{owners: owners, claims: claims, sidecars: []string{"deployment.redmine"}}.start(t)
		require.Equal(t, http.StatusOK, server.serve(http.MethodPost, "/export/dogu/redmine").Code)

		rr := server.serve(http.MethodGet, "/export/dogu")

		assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.JSONEq(t, `{"dogu":"redmine","volumePath":"/export/redmine","exporterPort":7022}`, rr.Body.String())
	})

	t.Run("Service that selects no V2 dogu is not found", func(t *testing.T) {
		for _, selected := range []string{"", "statefulset.nexus.0", "statefulset.idp-db.0"} {
			server := mnFixture{owners: owners, claims: claims, selected: selected}.start(t)

			rr := server.serve(http.MethodGet, "/export/dogu")

			assert.Equal(t, http.StatusNotFound, rr.Code, selected)
			assert.Contains(t, rr.Body.String(), "selects no V2 dogu", selected)
		}
	})
}
