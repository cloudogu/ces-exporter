package discovery

import (
	"context"
	"errors"
	"testing"

	cesdogu "github.com/cloudogu/ces-commons-lib/dogu"
	"github.com/cloudogu/cesapp-lib/core"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
)

func TestResourcesInventory(t *testing.T) {
	legacy := fixtureDogu("redmine", "redmine", "")
	legacy.Spec.DoguNamespace = "official"
	legacy.Status.InstalledVersion = "6.0.0"
	pending := fixtureDogu("pending", "pending", doguv3.DoguApiVersionV2)
	modern := resourceDogu()
	component := fixtureComponent("platform", "platform", "", false)
	component.Status.InstalledVersion = "1.2.0"
	uninstalled := fixtureComponent("pending-component", "pending-component", "", true)
	meta := fixtureMeta("web")
	meta.Labels = map[string]string{doguNameLabel: modern.Spec.Name}
	deployment := fixtureDeployment(meta)
	meta = fixtureMeta("database")
	meta.Labels = map[string]string{doguNameLabel: modern.Spec.Name}
	statefulSet := fixtureStatefulSet(meta, 0, 0)
	meta = fixtureMeta("legacy-app")
	meta.Labels = map[string]string{doguNameLabel: "redmine"}
	legacyWorkload := fixtureDeployment(meta)
	fixture := newResourceFixture(t, legacy, pending, modern, component, uninstalled, deployment, statefulSet, legacyWorkload)

	registry := resourceRegistry{versions: []cesdogu.SimpleNameVersion{registryVersion(t, "redmine", "5.9.0")}}
	resources, err := New(fixture).Resources(t.Context(), fixtureNamespace, registry)
	require.NoError(t, err)
	require.Equal(t, []Resource{
		{Owner: Owner{Type: OwnerComponent, Name: "platform", Category: Component}, Version: "1.2.0"},
		{Owner: Owner{Type: OwnerDogu, Name: "redmine", Category: DoguV2}, Version: "5.9.0", DoguName: "official/redmine"},
		{
			Owner: Owner{Type: OwnerDogu, Name: "nexus-cr", Category: DoguV3}, Version: "3.96.4-2", DoguName: "nexus",
			Workloads: ptr.To([]ResourceWorkload{
				{ResourceRef: ResourceRef{Kind: deploymentKind, Name: "web"}, DesiredReplicas: ptr.To(int32(1))},
				{ResourceRef: ResourceRef{Kind: statefulSetKind, Name: "database"}, DesiredReplicas: ptr.To(int32(0))},
			}),
		},
	}, resources)
	require.Equal(t, []string{doguNameLabel, doguNameLabel}, fixture.workloadSelectors)
	require.Equal(t, []fixtureRead{{"list", "deployments"}, {"list", "statefulsets"}}, fixture.reads)

	t.Run("reads installed CR status without a source registry", func(t *testing.T) {
		fixture := newResourceFixture(t, legacy)
		resources, err := New(fixture).Resources(t.Context(), fixtureNamespace, nil)
		require.NoError(t, err)
		require.Equal(t, []Resource{{
			Owner: Owner{Type: OwnerDogu, Name: "redmine", Category: DoguV2}, Version: "6.0.0", DoguName: "official/redmine",
		}}, resources)
		require.Empty(t, fixture.workloadSelectors)
	})
	t.Run("returns an explicit empty inventory", func(t *testing.T) {
		resources, err := New(newResourceFixture(t)).Resources(t.Context(), fixtureNamespace, nil)
		require.NoError(t, err)
		require.Equal(t, []Resource{}, resources)
	})
}

func TestResourcesRejectInvalidInventory(t *testing.T) {
	modern := resourceDogu()
	missingVersion := modern.DeepCopy()
	missingVersion.Spec.Version = ""
	duplicateOwner := modern.DeepCopy()
	duplicateOwner.Name = "other-nexus"
	meta := fixtureMeta("web")
	meta.Labels = map[string]string{doguNameLabel: modern.Spec.Name}
	invalidDeployment := fixtureDeployment(meta)
	invalidDeployment.Spec.Replicas = ptr.To(int32(-1))
	entry := registryVersion(t, "orphan", "1.0.0")

	for _, tc := range []struct {
		name, want string
		objects    []runtime.Object
		registry   V2VersionRegistry
	}{
		{name: "duplicate installed version", registry: resourceRegistry{versions: []cesdogu.SimpleNameVersion{entry, entry}}, want: `duplicate installed version entry for V2 Dogu "orphan"`},
		{name: "no CR for an installed version", registry: resourceRegistry{versions: []cesdogu.SimpleNameVersion{entry}}, want: `installed Dogus without a Dogu resource: ["orphan"]`},
		{name: "unsupported Dogu API version", objects: []runtime.Object{fixtureDogu("unknown", "unknown", "unsupported")}, want: `unsupported Dogu API version "unsupported" for Dogu "unknown"`},
		{name: "missing V3 version", objects: []runtime.Object{missingVersion}, want: `incomplete resource data for Dogu "nexus-cr"`},
		{name: "ambiguous V3 owner label", objects: []runtime.Object{modern, duplicateOwner}, want: `ambiguous workload label "nexus"`},
		{name: "negative replica count", objects: []runtime.Object{modern, invalidDeployment}, want: `incomplete workload data for Deployment "web" of V3 Dogu "nexus-cr"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resources, err := New(newResourceFixture(t, tc.objects...)).Resources(t.Context(), fixtureNamespace, tc.registry)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, resources)
		})
	}
	t.Run("no namespace", func(t *testing.T) {
		resources, err := New(newResourceFixture(t)).Resources(t.Context(), "", nil)
		require.ErrorContains(t, err, "resource discovery requires a namespace")
		require.Nil(t, resources)
	})
}

func TestResourcesPropagateReadFailures(t *testing.T) {
	readErr := errors.New("inventory read failed")
	for _, tc := range []struct {
		name, want string
		configure  func(*discoveryFixture) V2VersionRegistry
	}{
		{name: "Dogu list", configure: func(f *discoveryFixture) V2VersionRegistry { f.doguErr = readErr; return nil }, want: "list Dogus using v3beta1"},
		{name: "component list", configure: func(f *discoveryFixture) V2VersionRegistry { f.componentErr = readErr; return nil }, want: "list Components"},
		{name: "installed version registry", configure: func(*discoveryFixture) V2VersionRegistry { return resourceRegistry{err: readErr} }, want: "read installed V2 Dogu versions"},
		{name: "workload list", configure: func(f *discoveryFixture) V2VersionRegistry {
			f.readErrors[fixtureRead{"list", "statefulsets"}] = readErr
			return nil
		}, want: "discover V3 Dogu workloads: failed to list StatefulSets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResourceFixture(t, resourceDogu())
			resources, err := New(fixture).Resources(t.Context(), fixtureNamespace, tc.configure(fixture))
			require.ErrorIs(t, err, readErr)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, resources)
		})
	}
}

type resourceRegistry struct {
	versions []cesdogu.SimpleNameVersion
	err      error
}

func (r resourceRegistry) GetCurrentOfAll(context.Context) ([]cesdogu.SimpleNameVersion, error) {
	return r.versions, r.err
}

func registryVersion(t *testing.T, name cesdogu.SimpleName, value string) cesdogu.SimpleNameVersion {
	t.Helper()
	version, err := core.ParseVersion(value)
	require.NoError(t, err)
	return cesdogu.NewSimpleNameVersion(name, version)
}

func resourceDogu() *doguv3.Dogu {
	dogu := fixtureDogu("nexus-cr", "nexus", doguv3.DoguApiVersionV3)
	dogu.Spec.Version = "3.96.4-2"
	dogu.Status.InstalledVersion = "3.95.0"
	return dogu
}

func newResourceFixture(t *testing.T, objects ...runtime.Object) *discoveryFixture {
	t.Helper()
	fixture := newDiscoveryFixture(t, objects...)
	fixture.allComponents = true
	return fixture
}
