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
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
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
func (r *Reader) listWorkloads(ctx context.Context, namespace, selector string) ([]workload, error) {
	options := []client.ListOption{client.InNamespace(namespace)}
	if selector != "" {
		parsed, err := labels.Parse(selector)
		if err != nil {
			return nil, fmt.Errorf("failed to parse workload label selector %q: %w", selector, err)
		}
		options = append(options, client.MatchingLabelsSelector{Selector: parsed})
	}

	var deployments appsv1.DeploymentList
	if err := r.resources.List(ctx, &deployments, options...); err != nil {
		return nil, fmt.Errorf("failed to list Deployments in namespace %q: %w", namespace, err)
	}

	var sets appsv1.StatefulSetList
	if err := r.resources.List(ctx, &sets, options...); err != nil {
		return nil, fmt.Errorf("failed to list StatefulSets in namespace %q: %w", namespace, err)
	}

	workloads := make([]workload, 0, len(deployments.Items)+len(sets.Items))
	for i := range deployments.Items {
		workloads = append(workloads, deployment(&deployments.Items[i]))
	}
	for i := range sets.Items {
		workloads = append(workloads, statefulSet(&sets.Items[i]))
	}
	slices.SortFunc(workloads, func(a, b workload) int {
		return compareWorkloadRefs(a.ref, b.ref)
	})
	return workloads, nil
}

func compareWorkloadRefs(a, b ResourceRef) int {
	if cmp := strings.Compare(a.Kind, b.Kind); cmp != 0 {
		return cmp
	}
	return strings.Compare(a.Name, b.Name)
}

// hasClaimVolumes reports whether the volume list references any PVC.
func hasClaimVolumes(volumes []corev1.Volume) bool {
	return slices.ContainsFunc(volumes, func(v corev1.Volume) bool { return v.PersistentVolumeClaim != nil })
}

// appController reports whether the reference addresses the given apps/v1 kind.
func appController(ref *metav1.OwnerReference, kind string) bool {
	return ref != nil && ref.APIVersion == appsv1.SchemeGroupVersion.String() && ref.Kind == kind
}

// podWorkload follows controller references to a StatefulSet or, through a
// ReplicaSet, a Deployment. It returns nil when neither applies and reports
// controller read or UID verification failures.
func (r *Reader) podWorkload(ctx context.Context, pod *corev1.Pod) (*workload, error) {
	ref := metav1.GetControllerOf(pod)
	// The same name can be reused after deletion. Verify the UID at each hop
	// so an old pod cannot resolve to a replacement workload.
	switch {
	case appController(ref, statefulSetKind):
		var set appsv1.StatefulSet
		if err := r.resources.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: ref.Name}, &set); err != nil {
			return nil, fmt.Errorf("resolve StatefulSet %q for Pod %q: %w", ref.Name, pod.Name, err)
		}
		if set.UID == ref.UID {
			work := statefulSet(&set)
			return &work, nil
		}
		return nil, fmt.Errorf("verify StatefulSet %q UID for Pod %q: got %q, expected %q", ref.Name, pod.Name, set.UID, ref.UID)
	case appController(ref, replicaSetKind):
		var replicaSet appsv1.ReplicaSet
		if err := r.resources.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: ref.Name}, &replicaSet); err != nil {
			return nil, fmt.Errorf("resolve ReplicaSet %q for Pod %q: %w", ref.Name, pod.Name, err)
		}
		if replicaSet.UID != ref.UID {
			return nil, fmt.Errorf("verify ReplicaSet %q UID for Pod %q: got %q, expected %q", ref.Name, pod.Name, replicaSet.UID, ref.UID)
		}
		parent := metav1.GetControllerOf(&replicaSet)
		if !appController(parent, deploymentKind) {
			return nil, nil
		}
		var deploy appsv1.Deployment
		if err := r.resources.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: parent.Name}, &deploy); err != nil {
			return nil, fmt.Errorf("resolve Deployment %q for ReplicaSet %q: %w", parent.Name, replicaSet.Name, err)
		}
		if deploy.UID == parent.UID {
			work := deployment(&deploy)
			return &work, nil
		}
		return nil, fmt.Errorf("verify Deployment %q UID for ReplicaSet %q: got %q, expected %q", parent.Name, replicaSet.Name, deploy.UID, parent.UID)
	default:
		return nil, nil
	}
}

// workloadController identifies a Pod's Deployment or StatefulSet by resource
// reference and UID. The zero value means no supported controller was found.
type workloadController struct {
	ref ResourceRef
	uid types.UID
}

// attachPods links observed pods to selected claims through their verified
// workload controllers. It adds and sorts pod names in place and returns
// required API read failures. The caller must discard partial changes on error.
func (r *Reader) attachPods(ctx context.Context, namespace string, claims map[string]*Claim, workloads map[ResourceRef]workload) error {
	if !claimsHaveWorkloads(claims) {
		return nil
	}

	var pods corev1.PodList
	if err := r.resources.List(ctx, &pods, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("list Pods in namespace %q: %w", namespace, err)
	}
	replicaSets := map[types.UID]workloadController{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		parent := metav1.GetControllerOf(pod)
		if parent == nil || !slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool {
			return v.PersistentVolumeClaim != nil && claims[v.PersistentVolumeClaim.ClaimName] != nil
		}) {
			continue
		}
		work, err := r.inventoryPodController(ctx, namespace, pod.Name, parent, replicaSets)
		if err != nil {
			return err
		}
		if current, ok := workloads[work.ref]; !ok || current.meta.UID != work.uid {
			continue
		}
		attachPodToClaims(pod, work.ref, claims)
	}
	for _, claim := range claims {
		for _, use := range claim.Workloads {
			slices.Sort(use.PodNames)
		}
	}
	return nil
}

func claimsHaveWorkloads(claims map[string]*Claim) bool {
	for _, claim := range claims {
		if len(claim.Workloads) > 0 {
			return true
		}
	}
	return false
}

func (r *Reader) inventoryPodController(ctx context.Context, namespace, podName string, parent *metav1.OwnerReference, replicaSets map[types.UID]workloadController) (workloadController, error) {
	switch {
	case appController(parent, statefulSetKind):
		return workloadController{ref: ResourceRef{Kind: statefulSetKind, Name: parent.Name}, uid: parent.UID}, nil
	case appController(parent, replicaSetKind):
		// Several pods can share a ReplicaSet and its resolved Deployment.
		if work, cached := replicaSets[parent.UID]; cached {
			return work, nil
		}
		work, err := r.replicaSetDeployment(ctx, namespace, podName, parent)
		if err != nil {
			return workloadController{}, err
		}
		replicaSets[parent.UID] = work
		return work, nil
	default:
		return workloadController{}, nil
	}
}

func attachPodToClaims(pod *corev1.Pod, workload ResourceRef, claims map[string]*Claim) {
	for _, volume := range pod.Spec.Volumes {
		pvc := volume.PersistentVolumeClaim
		if pvc == nil {
			continue
		}
		claim := claims[pvc.ClaimName]
		if claim == nil {
			continue
		}
		for i := range claim.Workloads {
			use := &claim.Workloads[i]
			if use.Workload == workload && !slices.Contains(use.PodNames, pod.Name) {
				use.PodNames = append(use.PodNames, pod.Name)
			}
		}
	}
}

// replicaSetDeployment reads the ReplicaSet identified by ref and returns its
// Deployment reference and UID for comparison with the inventory. Missing,
// replaced, and standalone ReplicaSets yield a zero controller. Other read
// failures are returned with the ReplicaSet and Pod names.
func (r *Reader) replicaSetDeployment(ctx context.Context, namespace, podName string, ref *metav1.OwnerReference) (workloadController, error) {
	var rs appsv1.ReplicaSet
	err := r.resources.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, &rs)
	// A rollout can remove a ReplicaSet after the Pod list was read.
	if apierrors.IsNotFound(err) {
		return workloadController{}, nil
	}
	if err != nil {
		return workloadController{}, fmt.Errorf("read ReplicaSet %q for Pod %q: %w", ref.Name, podName, err)
	}
	parent := metav1.GetControllerOf(&rs)
	if rs.UID != ref.UID || !appController(parent, deploymentKind) {
		return workloadController{}, nil
	}
	return workloadController{ref: ResourceRef{Kind: deploymentKind, Name: parent.Name}, uid: parent.UID}, nil
}
