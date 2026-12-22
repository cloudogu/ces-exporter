package discovery

import (
	"errors"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v3/api/v2"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
)

func TestInventoryClaimsOf(t *testing.T) {
	owner := Owner{Type: OwnerDogu, Name: "database", Category: DoguV3}
	first := Claim{ClaimKey: ClaimKey{OwnerDogu, "database", "cache"}}
	last := Claim{ClaimKey: ClaimKey{OwnerDogu, "database", "data"}}
	inventory := Inventory{Claims: []Claim{
		last,
		{ClaimKey: ClaimKey{OwnerComponent, "database", "component-data"}},
		{ClaimKey: ClaimKey{OwnerDogu, "other", "other-data"}},
		first,
	}}

	require.Equal(t, []Claim{first, last}, inventory.ClaimsOf(owner))
	require.Equal(t, last, inventory.Claims[0])
	require.Empty(t, inventory.ClaimsOf(Owner{Type: OwnerDogu, Name: "missing"}))
}

// TestInventoryMixedOwners verifies the default category selection, canonical IDs,
// retained StatefulSet claims and attachment of pods to current workload UIDs.
func TestInventoryMixedOwners(t *testing.T) {
	// Give each owner different CR and workload names so alias matching is observable.
	legacy := fixtureDogu("legacy-cr", "official/legacy", doguv3.DoguApiVersionV2)
	modern := fixtureDogu("modern-cr", "official/modern", doguv3.DoguApiVersionV3)
	component := fixtureComponent("database-cr", "database", fixtureNamespace, true)
	legacyWork := fixtureDeployment(fixtureMeta("legacy-app"),
		fixtureVolume("data", "legacy-cr"), fixtureVolume("same-claim", "legacy-cr"), fixtureVolume("other", "unrelated"))
	legacyWork.Spec.Template.Labels = map[string]string{doguv2.DoguLabelName: "legacy"}
	modernWork := fixtureStatefulSet(fixtureMeta("modern-set"), 2, 1, *fixturePVC("home", nil), *fixturePVC("cache", nil))
	modern.Status.VolumeStatus = []doguv3.VolumeStatus{
		fixtureVolumeStatus("cache-modern-set-2", statefulSetKind, modernWork.Name),
		fixtureVolumeStatus("home-modern-set-0", statefulSetKind, modernWork.Name),
		fixtureVolumeStatus("home-modern-set-2", statefulSetKind, modernWork.Name),
	}
	componentWork := fixtureStatefulSet(fixtureMeta("database-set"), 0, 0, *fixturePVC("data", nil))
	// Component metadata uses the operator's component label, while the PVC only needs backup scope.
	componentWork.Labels = map[string]string{componentv1.ComponentNameLabelKey: "database"}
	componentClaim := fixturePVC("data-database-set-0", map[string]string{BackupScopeLabel: ""})
	retained := fixturePVC("home-modern-set-0", nil)
	active := fixturePVC("home-modern-set-2", map[string]string{doguNameLabel: "modern-cr"})
	active.OwnerReferences = []metav1.OwnerReference{fixtureRef("apps/v1", "StatefulSet", modernWork)}

	rs := fixtureReplicaSet(fixtureMeta("legacy-rs"))
	rs.OwnerReferences = []metav1.OwnerReference{fixtureRef("apps/v1", "Deployment", legacyWork)}
	rsRef := fixtureRef("apps/v1", "ReplicaSet", rs)
	modernRef := fixtureRef("apps/v1", "StatefulSet", modernWork)
	staleRef := modernRef
	staleRef.UID = "previous-statefulset"
	missingRS := rsRef
	missingRS.Name, missingRS.UID = "removed-rs", "removed-rs-uid"

	// The missing V2 data claim is recorded before the StatefulSet PVCs are listed.
	f := newDiscoveryFixture(t, legacy, modern, component, fixtureDogu("ephemeral", "ephemeral", ""),
		fixtureDogu("unknown", "unknown", "v9"),
		fixtureComponent("stateless", "stateless", "", false), fixtureComponent("foreign", "foreign", "another-namespace", true),
		legacyWork, modernWork, componentWork, rs, fixtureDeployment(fixtureMeta("without-volumes")),
		fixturePVC("legacy-cr", nil), fixturePVC("unrelated", nil), active, retained, fixturePVC("cache-modern-set-2", nil),
		componentClaim, fixturePVC("home-modern-set-02", nil), fixturePVC("home-modern-set--1", nil),
		fixturePVC("data-database-set-1", nil),
		fixturePod("legacy-z", []metav1.OwnerReference{rsRef},
			fixtureVolume("data", "legacy-cr"), fixtureVolume("duplicate", "legacy-cr"), fixtureVolume("external", "unrelated")),
		fixturePod("legacy-a", []metav1.OwnerReference{rsRef}, fixtureVolume("data", "legacy-cr")),
		fixturePod("old-replicaset", []metav1.OwnerReference{missingRS}, fixtureVolume("data", "legacy-cr")),
		fixturePod("modern-set-2", []metav1.OwnerReference{modernRef}, fixtureVolume("home", active.Name)),
		fixturePod("old-statefulset", []metav1.OwnerReference{staleRef}, fixtureVolume("home", active.Name)),
		fixturePod("uncontrolled", nil, fixtureVolume("home", active.Name)),
		fixturePod("unrelated-pod", []metav1.OwnerReference{rsRef}, fixtureVolume("other", "unrelated")),
	)

	got, err := f.discovery().Inventory(t.Context(), fixtureNamespace)

	// Verify stable ordering and keep only current pod references. Retained claims are still eligible.
	require.NoError(t, err)
	require.Equal(t, []Owner{
		{Type: OwnerComponent, Name: "database-cr", Category: Component},
		{Type: OwnerDogu, Name: "ephemeral", Category: DoguV2},
		{Type: OwnerDogu, Name: "legacy-cr", Category: DoguV2},
		{Type: OwnerDogu, Name: "modern-cr", Category: DoguV3},
	}, got.Owners)
	require.Equal(t, []Claim{
		{ClaimKey: ClaimKey{OwnerDogu, "modern-cr", "cache-modern-set-2"}, Workloads: []ClaimWorkload{
			{Workload: ResourceRef{"StatefulSet", "modern-set"}, DesiredReplicas: 1, Ordinal: ptr.To(int32(2))},
		}},
		{ClaimKey: ClaimKey{OwnerComponent, "database-cr", "data-database-set-0"}, Workloads: []ClaimWorkload{
			{Workload: ResourceRef{"StatefulSet", "database-set"}, Ordinal: ptr.To(int32(0))},
		}},
		{ClaimKey: ClaimKey{OwnerDogu, "modern-cr", "home-modern-set-0"}, Workloads: []ClaimWorkload{
			{Workload: ResourceRef{"StatefulSet", "modern-set"}, DesiredReplicas: 1, Ordinal: ptr.To(int32(0))},
		}},
		{ClaimKey: ClaimKey{OwnerDogu, "modern-cr", "home-modern-set-2"}, Workloads: []ClaimWorkload{
			{Workload: ResourceRef{"StatefulSet", "modern-set"}, DesiredReplicas: 1, Ordinal: ptr.To(int32(2)), PodNames: []string{"modern-set-2"}},
		}},
		{ClaimKey: ClaimKey{OwnerDogu, "legacy-cr", "legacy-cr"}, Workloads: []ClaimWorkload{
			{Workload: ResourceRef{"Deployment", "legacy-app"}, DesiredReplicas: 1, PodNames: []string{"legacy-a", "legacy-z"}},
		}},
	}, got.Claims)

	for _, owner := range got.Owners {
		scoped, err := f.discovery().InventoryForOwner(t.Context(), fixtureNamespace, owner.Type, owner.Name)
		require.NoError(t, err)
		require.Equal(t, []Owner{owner}, scoped.Owners)
		require.ElementsMatch(t, got.ClaimsOf(owner), scoped.Claims)
	}
}

func TestInventoryForOwnerScopesValidation(t *testing.T) {
	requested := fixtureDogu("requested", "official/alias", doguv3.DoguApiVersionV3)
	requested.Status.VolumeStatus = []doguv3.VolumeStatus{{ClaimName: "requested-data"}}
	broken := fixtureDogu("broken", "official/broken", doguv3.DoguApiVersionV3)
	broken.Status.VolumeStatus = []doguv3.VolumeStatus{{ClaimName: "missing-data"}}
	component := fixtureComponent("requested", "release", fixtureNamespace, true)
	brokenComponent := fixtureComponent("broken-component", "", fixtureNamespace, true)
	f := newDiscoveryFixture(t, requested, broken, component, brokenComponent, fixturePVC("requested-data", nil))
	discover := f.discovery()

	got, err := discover.InventoryForOwner(t.Context(), fixtureNamespace, OwnerDogu, "requested")
	require.NoError(t, err)
	require.Equal(t, []Owner{{Type: OwnerDogu, Name: "requested", Category: DoguV3}}, got.Owners)
	require.Equal(t, []Claim{{ClaimKey: ClaimKey{OwnerDogu, "requested", "requested-data"}, Workloads: []ClaimWorkload{}}}, got.Claims)

	got, err = discover.InventoryForOwner(t.Context(), fixtureNamespace, OwnerComponent, "requested")
	require.NoError(t, err)
	require.Equal(t, []Owner{{Type: OwnerComponent, Name: "requested", Category: Component}}, got.Owners)
	require.Empty(t, got.Claims)

	got, err = discover.InventoryForOwner(t.Context(), fixtureNamespace, OwnerDogu, "alias")
	require.NoError(t, err)
	require.Equal(t, Inventory{Owners: []Owner{}, Claims: []Claim{}}, got)

	got, err = discover.InventoryForOwner(t.Context(), fixtureNamespace, OwnerDogu, "broken")
	require.ErrorIs(t, err, ErrMissingClaim)
	require.Zero(t, got)
}

func TestInventoryForOwnerChecksV2ConflictsOnSelectedWorkloads(t *testing.T) {
	legacy := fixtureDogu("legacy", "official/legacy", doguv3.DoguApiVersionV2)
	first := fixtureDogu("first", "official/shared", doguv3.DoguApiVersionV2)
	second := fixtureDogu("second", "official/shared", doguv3.DoguApiVersionV2)
	work := fixtureDeployment(fixtureMeta("shared-app"), fixtureVolume("data", "first"))
	work.Spec.Template.Labels = map[string]string{doguv2.DoguLabelName: "shared"}
	discover := newDiscoveryFixture(t, legacy, first, second, work).discovery()

	got, err := discover.InventoryForOwner(t.Context(), fixtureNamespace, OwnerDogu, "legacy")
	require.NoError(t, err)
	require.Equal(t, []Owner{{Type: OwnerDogu, Name: "legacy", Category: DoguV2}}, got.Owners)
	require.Empty(t, got.Claims)

	got, err = discover.InventoryForOwner(t.Context(), fixtureNamespace, OwnerDogu, "first")
	require.ErrorIs(t, err, ErrConflictingOwnership)
	require.Zero(t, got)
}

// TestDiscoverySkipsUnsupportedWorkloads verifies that a Job and a standalone
// ReplicaSet contribute no workload references or pod volumes for a V2 data PVC.
func TestDiscoverySkipsUnsupportedWorkloads(t *testing.T) {
	volume := fixtureVolume("data", "legacy")
	job := &batchv1.Job{ObjectMeta: fixtureMeta("job"), Spec: batchv1.JobSpec{Template: fixtureTemplate(volume)}}
	rs := fixtureReplicaSet(fixtureMeta("standalone"), volume)
	job.Labels = map[string]string{doguv2.DoguLabelName: "legacy"}
	rs.Labels = job.Labels
	f := newDiscoveryFixture(t, fixtureDogu("legacy", "legacy", ""), fixturePVC("legacy", nil), job, rs)
	discover := f.discovery()

	inventory, err := discover.Inventory(t.Context(), fixtureNamespace, WithCategories(DoguV2))
	require.NoError(t, err)
	require.Equal(t, []Claim{{ClaimKey: ClaimKey{OwnerDogu, "legacy", "legacy"}, Workloads: []ClaimWorkload{}}}, inventory.Claims)
	// Inventory needs the direct V2 PVC read and the two supported workload lists.
	require.ElementsMatch(t, []fixtureRead{
		{"get", "persistentvolumeclaims"}, {"list", "deployments"}, {"list", "statefulsets"},
	}, f.reads)

	f.reads = nil
	jobPod := fixturePod("job-pod", []metav1.OwnerReference{fixtureRef("batch/v1", "Job", job)}, volume)
	selection, err := discover.ResolvePod(t.Context(), jobPod, DoguV2)
	require.NoError(t, err)
	require.Empty(t, selection.Volumes)
	require.Empty(t, f.reads)

	rsPod := fixturePod("standalone-pod", []metav1.OwnerReference{fixtureRef("apps/v1", "ReplicaSet", rs)}, volume)
	selection, err = discover.ResolvePod(t.Context(), rsPod, DoguV2)
	require.NoError(t, err)
	require.Empty(t, selection.Volumes)
	// A ReplicaSet must be read once to determine whether it belongs to a Deployment.
	require.Equal(t, []fixtureRead{{"get", "replicasets"}}, f.reads)
}

func TestInventoryDoguListError(t *testing.T) {
	f := newDiscoveryFixture(t)
	f.doguErr = errors.New("dogu list denied")

	got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, WithCategories(DoguV2))

	require.ErrorIs(t, err, f.doguErr)
	require.ErrorContains(t, err, "using v3beta1")
	require.Zero(t, got)
	require.Equal(t, 1, f.doguListCalls)
}

// TestInventoryCategorySelection verifies invalid input, explicit category filtering,
// namespaced ownership and the early return when no qualifying owner exists.
func TestInventoryCategorySelection(t *testing.T) {
	t.Run("invalid input", func(t *testing.T) {
		// Invalid scope and categories fail before Discovery needs any client.
		discover := New(nil)
		got, err := discover.Inventory(t.Context(), "")
		require.ErrorContains(t, err, "requires a namespace")
		require.Zero(t, got)

		got, err = discover.Inventory(t.Context(), fixtureNamespace, WithCategories(DoguV2, "invalid"))
		require.ErrorContains(t, err, "unknown discovery category")
		require.Zero(t, got)
	})

	t.Run("empty selected namespace", func(t *testing.T) {
		foreign := fixtureDogu("foreign", "official/foreign", doguv3.DoguApiVersionV3)
		foreign.Namespace = "other"
		f := newDiscoveryFixture(t, foreign, fixtureDogu("default-v2", "default-v2", ""), fixtureComponent("db", "db", "", true))
		f.componentErr = errors.New("component API must not be used")

		got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, WithCategories(DoguV3, DoguV3))

		// Duplicate category input does not widen the scope or cause Kubernetes workload reads.
		require.NoError(t, err)
		require.Equal(t, Inventory{Owners: []Owner{}, Claims: []Claim{}}, got)
		require.Empty(t, f.reads)
	})

	t.Run("invalid component", func(t *testing.T) {
		f := newDiscoveryFixture(t, fixtureComponent("broken", "", "", true))
		got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, WithCategories(Component))

		// An eligible Component needs spec.name for workload selection.
		require.ErrorContains(t, err, "missing spec.name")
		require.Zero(t, got)
		require.Zero(t, f.doguListCalls)
	})
}

// TestInventoryLegacyClaimFailures checks missing, contradictory and block-mode V2
// PVC evidence and ensures a duplicate claim cannot be assigned to different owners.
func TestInventoryLegacyClaimFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		objects func() []runtime.Object
		want    error
	}{
		{name: "missing claim referenced by workload", want: ErrMissingClaim, objects: func() []runtime.Object {
			d := fixtureDeployment(fixtureMeta("legacy-app"), fixtureVolume("data", "legacy"))
			d.OwnerReferences = []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "Deployment", Name: "irrelevant"},
				{APIVersion: doguv2.GroupVersion.String(), Kind: "Dogu", Name: "legacy"},
			}
			return []runtime.Object{d}
		}},
		{name: "contradictory claim label", want: ErrConflictingOwnership, objects: func() []runtime.Object {
			return []runtime.Object{fixturePVC("legacy", map[string]string{doguNameLabel: "different-dogu"})}
		}},
		{name: "block claim", want: ErrUnsupportedBlockPVC, objects: func() []runtime.Object {
			pvc := fixturePVC("legacy", nil)
			pvc.Spec.VolumeMode = ptr.To(corev1.PersistentVolumeBlock)
			return []runtime.Object{pvc}
		}},
		{name: "two Dogus match one workload", want: ErrConflictingOwnership, objects: func() []runtime.Object {
			d := fixtureDeployment(fixtureMeta("shared"), fixtureVolume("data", "legacy"))
			d.Labels = map[string]string{doguv2.DoguLabelName: "alias"}
			return []runtime.Object{d, fixtureDogu("other", "testing/alias", "")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Combine the default V2 owner with this case's PVC and workload evidence.
			objects := append([]runtime.Object{fixtureDogu("legacy", "official/alias", "")}, tc.objects()...)
			f := newDiscoveryFixture(t, objects...)

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, WithCategories(DoguV2))

			// The sentinel identifies the failure, and owners collected earlier are discarded.
			require.ErrorIs(t, err, tc.want)
			require.Zero(t, got)
		})
	}
}

// TestInventoryKubernetesReadFailures checks that required reads retain their error
// and that a failed read aborts discovery even after an owner or claim was collected.
func TestInventoryKubernetesReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name, verb, resource, wantContext string
	}{
		{"data claim", "get", "persistentvolumeclaims", "read data PVC"},
		{"deployments", "list", "deployments", "list Deployments"},
		{"stateful sets", "list", "statefulsets", "list StatefulSets"},
		{"pod enrichment", "list", "pods", "list Pods"},
		{"replica set enrichment", "get", "replicasets", "read ReplicaSet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Seed a valid deployment and its pod so every failing read is reachable.
			d := fixtureDeployment(fixtureMeta("legacy-app"), fixtureVolume("data", "legacy"))
			d.Labels = map[string]string{doguv2.DoguLabelName: "legacy"}
			rs := fixtureReplicaSet(fixtureMeta("legacy-rs"))
			rs.OwnerReferences = []metav1.OwnerReference{fixtureRef("apps/v1", "Deployment", d)}
			pod := fixturePod("legacy-pod", []metav1.OwnerReference{fixtureRef("apps/v1", "ReplicaSet", rs)}, fixtureVolume("data", "legacy"))
			f := newDiscoveryFixture(t, fixtureDogu("legacy", "legacy", ""), d, rs, pod, fixturePVC("legacy", nil))
			denied := errors.New("Kubernetes read denied")
			f.readErrors[fixtureRead{tc.verb, tc.resource}] = denied

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, WithCategories(DoguV2))

			// Callers receive the original cause and the failed resource context.
			require.ErrorIs(t, err, denied)
			require.ErrorContains(t, err, tc.wantContext)
			require.Zero(t, got)
		})
	}
}
