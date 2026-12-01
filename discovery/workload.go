package discovery

import (
	"context"
	"fmt"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

const (
	// deploymentKind identifies a Deployment in workload and controller references.
	deploymentKind = "Deployment"
	// statefulSetKind identifies a StatefulSet in workload and controller references.
	statefulSetKind = "StatefulSet"
	// replicaSetKind identifies the intermediate controller for Deployment pods.
	replicaSetKind = "ReplicaSet"
)

// workload exposes the fields needed for claim qualification across controllers.
type workload struct {
	ref            ResourceRef
	meta           metav1.ObjectMeta
	template       corev1.PodTemplateSpec
	replicas       int32
	start          int32
	claimTemplates []corev1.PersistentVolumeClaim
}

// supported reports whether the workload can contribute claims to the inventory.
func (w workload) supported() bool {
	return w.ref.Kind == deploymentKind || w.ref.Kind == statefulSetKind
}

// deployment converts a Deployment to the common workload representation.
func deployment(d *appsv1.Deployment) workload {
	return workload{
		ref:  ResourceRef{Kind: deploymentKind, Name: d.Name},
		meta: d.ObjectMeta, template: d.Spec.Template, replicas: ptr.Deref(d.Spec.Replicas, 1),
	}
}

// statefulSet converts a StatefulSet and keeps its claim templates and first
// replica ordinal for claim lookup.
func statefulSet(s *appsv1.StatefulSet) workload {
	work := workload{
		ref:  ResourceRef{Kind: statefulSetKind, Name: s.Name},
		meta: s.ObjectMeta, template: s.Spec.Template, replicas: ptr.Deref(s.Spec.Replicas, 1),
		claimTemplates: s.Spec.VolumeClaimTemplates,
	}
	if s.Spec.Ordinals != nil {
		work.start = s.Spec.Ordinals.Start
	}
	return work
}

// listWorkloads returns the supported workloads ordered by kind and name.
func (r *reader) listWorkloads(ctx context.Context, namespace string) ([]workload, error) {
	apps := r.kube.AppsV1()
	deployments, err := apps.Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Deployments in namespace %q: %w", namespace, err)
	}
	sets, err := apps.StatefulSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list StatefulSets in namespace %q: %w", namespace, err)
	}
	workloads := make([]workload, 0, len(deployments.Items)+len(sets.Items))
	for i := range deployments.Items {
		workloads = append(workloads, deployment(&deployments.Items[i]))
	}
	for i := range sets.Items {
		workloads = append(workloads, statefulSet(&sets.Items[i]))
	}
	slices.SortFunc(workloads, func(a, b workload) int {
		if cmp := strings.Compare(a.ref.Kind, b.ref.Kind); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ref.Name, b.ref.Name)
	})
	return workloads, nil
}

// hasClaimVolumes reports whether the volume list references any PVC.
func hasClaimVolumes(volumes []corev1.Volume) bool {
	return slices.ContainsFunc(volumes, func(v corev1.Volume) bool { return v.PersistentVolumeClaim != nil })
}

// appController reports whether the reference addresses the given apps/v1 kind.
func appController(ref *metav1.OwnerReference, kind string) bool {
	return ref != nil && ref.APIVersion == appsv1.SchemeGroupVersion.String() && ref.Kind == kind
}

// podWorkload follows the pod's controller references to a supported workload
// or to a known unsupported controller for diagnostics.
func (r *reader) podWorkload(ctx context.Context, pod *corev1.Pod) (*workload, error) {
	apps := r.kube.AppsV1()
	ref := metav1.GetControllerOf(pod)
	// The same name can be reused after deletion. Verify the UID at each hop
	// so an old pod cannot resolve to a replacement workload.
	switch {
	case appController(ref, statefulSetKind):
		set, err := apps.StatefulSets(pod.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("resolve StatefulSet %q for Pod %q: %w", ref.Name, pod.Name, err)
		}
		if set.UID == ref.UID {
			work := statefulSet(set)
			return &work, nil
		}
		return nil, fmt.Errorf("StatefulSet %q UID does not match the controller of Pod %q", ref.Name, pod.Name)
	case appController(ref, replicaSetKind):
		replicaSet, err := apps.ReplicaSets(pod.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("resolve ReplicaSet %q for Pod %q: %w", ref.Name, pod.Name, err)
		}
		if replicaSet.UID != ref.UID {
			return nil, fmt.Errorf("ReplicaSet %q UID does not match the controller of Pod %q", ref.Name, pod.Name)
		}
		parent := metav1.GetControllerOf(replicaSet)
		if !appController(parent, deploymentKind) {
			// A standalone ReplicaSet has a template but no Deployment endpoint.
			work := workload{
				ref:  ResourceRef{Kind: replicaSetKind, Name: replicaSet.Name},
				meta: replicaSet.ObjectMeta, template: replicaSet.Spec.Template,
			}
			return &work, nil
		}
		deploy, err := apps.Deployments(pod.Namespace).Get(ctx, parent.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("resolve Deployment %q for ReplicaSet %q: %w", parent.Name, replicaSet.Name, err)
		}
		if deploy.UID == parent.UID {
			work := deployment(deploy)
			return &work, nil
		}
		return nil, fmt.Errorf("Deployment %q UID does not match the controller of ReplicaSet %q", parent.Name, replicaSet.Name)
	default:
		return r.unsupportedPodWorkload(ctx, pod, ref)
	}
}

// attachPods links observed pods to selected claims through their verified
// workload controllers. It adds references to the claims in place.
func (r *reader) attachPods(ctx context.Context, namespace string, claims map[string]*Claim, workloads []workload) error {
	pods, err := r.kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list Pods in namespace %q: %w", namespace, err)
	}
	workloadUIDs := make(map[ResourceRef]types.UID, len(workloads))
	for _, workload := range workloads {
		workloadUIDs[workload.ref] = workload.meta.UID
	}
	// controller records the resolved workload identity for a pod.
	type controller struct {
		ref ResourceRef
		uid types.UID
	}
	replicaSets := map[types.UID]controller{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		parent := metav1.GetControllerOf(pod)
		if parent == nil || !slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool {
			return v.PersistentVolumeClaim != nil && claims[v.PersistentVolumeClaim.ClaimName] != nil
		}) {
			continue
		}
		var work controller
		switch {
		case appController(parent, statefulSetKind):
			work = controller{ref: ResourceRef{Kind: statefulSetKind, Name: parent.Name}, uid: parent.UID}
		case appController(parent, replicaSetKind):
			// Several pods may share a ReplicaSet. Reuse its resolved parent
			// while checking Deployment identity against the inventory snapshot.
			var cached bool
			work, cached = replicaSets[parent.UID]
			if !cached {
				rs, err := r.kube.AppsV1().ReplicaSets(namespace).Get(ctx, parent.Name, metav1.GetOptions{})
				// A ReplicaSet may disappear during a rollout between reads.
				// Omit the stale pod reference in that case.
				if err != nil && !apierrors.IsNotFound(err) {
					return fmt.Errorf("read ReplicaSet %q for Pod %q: %w", parent.Name, pod.Name, err)
				}
				if err == nil && rs.UID == parent.UID {
					ref := metav1.GetControllerOf(rs)
					if appController(ref, deploymentKind) {
						work = controller{ref: ResourceRef{Kind: deploymentKind, Name: ref.Name}, uid: ref.UID}
					}
				}
				replicaSets[parent.UID] = work
			}
		}
		if uid, ok := workloadUIDs[work.ref]; !ok || uid != work.uid {
			continue
		}
		for _, volume := range pod.Spec.Volumes {
			pvc := volume.PersistentVolumeClaim
			if pvc == nil || claims[pvc.ClaimName] == nil {
				continue
			}
			claim := claims[pvc.ClaimName]
			for i := range claim.Workloads {
				use := &claim.Workloads[i]
				if use.Workload == work.ref && !slices.Contains(use.PodNames, pod.Name) {
					use.PodNames = append(use.PodNames, pod.Name)
				}
			}
		}
	}
	for _, claim := range claims {
		for _, use := range claim.Workloads {
			slices.Sort(use.PodNames)
		}
	}
	return nil
}
