package discovery

import (
	"fmt"
	"testing"

	doguv2 "github.com/cloudogu/k8s-dogu-lib/v3/api/v2"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// TestUnsupportedWorkloadsReportFindingsAndBlockPodResolution verifies the two
// public outcomes for a PVC used by each known unsupported controller kind.
func TestUnsupportedWorkloadsReportFindingsAndBlockPodResolution(t *testing.T) {
	for _, kind := range []string{"CronJob", "Job", "DaemonSet", "ReplicaSet", "ReplicationController"} {
		t.Run(kind, func(t *testing.T) {
			// A qualifying legacy claim is mounted by this standalone controller.
			meta := fixtureMeta("diagnostic")
			meta.Labels = map[string]string{doguv2.DoguLabelName: "legacy"}
			work, apiVersion := fixtureDiagnosticController(t, kind, meta, fixtureVolume("data", "legacy"))
			pod := fixturePod("pod", []metav1.OwnerReference{fixtureRef(apiVersion, kind, work)}, fixtureVolume("data", "legacy"))
			f := newDiscoveryFixture(t, fixtureDogu("legacy", "legacy", ""), work, fixturePVC("legacy", nil))
			discover := f.discovery()

			inventory, err := discover.Inventory(t.Context(), fixtureNamespace, DoguV2)

			// Inventory retains the legacy PVC and reports which workload could not export it.
			require.NoError(t, err)
			require.Len(t, inventory.Claims, 1)
			require.Empty(t, inventory.Claims[0].Workloads)
			require.Equal(t, []Finding{{
				Resources: []ResourceRef{{kind, "diagnostic"}, {"PersistentVolumeClaim", "legacy"}},
				Message:   fmt.Sprintf("unsupported %s \"diagnostic\" references migration candidate PVC \"legacy\" for doguv2 \"legacy\"", kind),
			}}, inventory.Findings)

			selection, err := discover.ResolvePod(t.Context(), pod, DoguV2)

			// The same finding is blocking for a concrete pod export request.
			require.ErrorIs(t, err, ErrUnsupportedWorkload)
			require.ErrorContains(t, err, kind)
			require.Zero(t, selection)
		})
	}
}

// TestScheduledJobUsesCronJobTemplate checks that child workloads cannot
// contribute stale or duplicate claim evidence and that pod resolution follows the current parent.
func TestScheduledJobUsesCronJobTemplate(t *testing.T) {
	meta := fixtureMeta("schedule")
	meta.Labels = map[string]string{doguv2.DoguLabelName: "legacy"}
	cron, _ := fixtureDiagnosticController(t, "CronJob", meta, fixtureVolume("data", "legacy"))
	childMeta := fixtureMeta("scheduled-run")
	childMeta.Labels = meta.Labels
	childMeta.OwnerReferences = []metav1.OwnerReference{fixtureRef("batch/v1", "CronJob", cron)}
	job, _ := fixtureDiagnosticController(t, "Job", childMeta, fixtureVolume("stale", "previous"))
	pod := fixturePod("scheduled-pod", []metav1.OwnerReference{fixtureRef("batch/v1", "Job", job)}, fixtureVolume("mount", "legacy"))
	f := newDiscoveryFixture(t, fixtureDogu("legacy", "legacy", ""), cron, job, fixturePVC("legacy", nil))
	discover := f.discovery()

	got, err := discover.Inventory(t.Context(), fixtureNamespace, DoguV2)

	// Only the CronJob owns the finding even though its Job still exists.
	require.NoError(t, err)
	require.Len(t, got.Findings, 1)
	require.Equal(t, ResourceRef{"CronJob", "schedule"}, got.Findings[0].Resources[0])

	selection, err := discover.ResolvePod(t.Context(), pod, DoguV2)

	// A pod reached through its Job uses the current CronJob template.
	require.ErrorIs(t, err, ErrUnsupportedWorkload)
	require.ErrorContains(t, err, "CronJob \"schedule\"")
	require.Zero(t, selection)
}

// TestResolvePodDiagnosticControllerFailures verifies errors for missing or
// replaced unsupported controllers and for a missing CronJob parent.
func TestResolvePodDiagnosticControllerFailures(t *testing.T) {
	for _, operation := range []string{"missing job", "replaced job", "missing parent"} {
		t.Run(operation, func(t *testing.T) {
			// Keep the pod reference fixed while removing or replacing the referenced object.
			parent, _ := fixtureDiagnosticController(t, "CronJob", fixtureMeta("missing-cron"))
			meta := fixtureMeta("job")
			meta.OwnerReferences = []metav1.OwnerReference{fixtureRef("batch/v1", "CronJob", parent)}
			job, _ := fixtureDiagnosticController(t, "Job", meta)
			pod := fixturePod("pod", []metav1.OwnerReference{fixtureRef("batch/v1", "Job", job)}, fixtureVolume("data", "claim"))
			var objects []runtime.Object
			want := "read Job"
			switch operation {
			case "replaced job":
				job.SetUID("replacement")
				objects = append(objects, job)
				want = "UID does not match"
			case "missing parent":
				objects = append(objects, job)
				want = "resolve CronJob"
			}
			f := newDiscoveryFixture(t, objects...)
			got, err := f.discovery().ResolvePod(t.Context(), pod)

			// A broken controller chain does not reach owner or PVC discovery.
			require.ErrorContains(t, err, want)
			require.Zero(t, got)
			require.Empty(t, f.dogus.Actions())
		})
	}
}

// TestInventoryUnsupportedV3ClaimRequiresLivePVC verifies that a rendered
// unsupported workload yields a finding only when its referenced claim exists.
func TestInventoryUnsupportedV3ClaimRequiresLivePVC(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprintf("PVC exists=%t", live), func(t *testing.T) {
			// Helm declares the DaemonSet and its claim, including when the PVC has not materialized.
			meta := fixtureMeta("diagnostic")
			meta.Annotations = fixtureReleaseAnnotations("db")
			meta.Labels = map[string]string{doguNameLabel: "db"}
			work, _ := fixtureDiagnosticController(t, "DaemonSet", meta, fixtureVolume("data", "data"))
			manifest := "apiVersion: apps/v1\nkind: DaemonSet\nmetadata: {name: diagnostic}\n" +
				"---\napiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data}\n"
			objects := []runtime.Object{fixtureDogu("db", "db", doguv3.DoguApiVersionV3), work,
				fixtureHelmSecret(t, "db", fixtureNamespace, 1, "deployed", manifest)}
			if live {
				objects = append(objects, fixturePVC("data", nil))
			}
			f := newDiscoveryFixture(t, objects...)
			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace)

			// Unsupported workloads never contribute claims, and missing claims do not create findings.
			require.NoError(t, err)
			require.Empty(t, got.Claims)
			if live {
				require.Len(t, got.Findings, 1)
				require.Equal(t, ResourceRef{"DaemonSet", "diagnostic"}, got.Findings[0].Resources[0])
			} else {
				require.Empty(t, got.Findings)
			}
		})
	}
}

// TestInventoryOrdersDiagnosticFindingsAndRejectsAmbiguousOwners verifies
// stable findings for multiple controllers and conflict handling during diagnostics.
func TestInventoryOrdersDiagnosticFindingsAndRejectsAmbiguousOwners(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflicting owner=%t", conflict), func(t *testing.T) {
			// Two standalone controllers reference the same data claim in reverse name order.
			z := fixtureMeta("z-run")
			z.Labels = map[string]string{doguv2.DoguLabelName: "alias"}
			a := fixtureMeta("a-run")
			a.Labels = z.Labels
			last, _ := fixtureDiagnosticController(t, "Job", z, fixtureVolume("data", "legacy"))
			first, _ := fixtureDiagnosticController(t, "Job", a, fixtureVolume("data", "legacy"))
			objects := []runtime.Object{fixtureDogu("legacy", "official/alias", ""), fixturePVC("legacy", nil), last, first}
			if conflict {
				objects = append(objects, fixtureDogu("other", "testing/alias", ""))
			}
			f := newDiscoveryFixture(t, objects...)

			got, err := f.discovery().Inventory(t.Context(), fixtureNamespace, DoguV2)

			// An ambiguous controller aborts even the diagnostic path. Otherwise order is stable.
			if conflict {
				require.ErrorIs(t, err, ErrConflictingOwnership)
				require.Zero(t, got)
				return
			}
			require.NoError(t, err)
			require.Len(t, got.Findings, 2)
			require.Equal(t, ResourceRef{"Job", "a-run"}, got.Findings[0].Resources[0])
			require.Equal(t, ResourceRef{"Job", "z-run"}, got.Findings[1].Resources[0])
		})
	}
}
