package discovery

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// unsupportedKind describes a built-in workload examined for findings.
type unsupportedKind struct {
	kind     string
	resource schema.GroupVersionResource
}

// unsupportedKinds lists the built-in workload controllers that have PVC
// references but cannot serve as discovery export endpoints.
var unsupportedKinds = []unsupportedKind{
	{"CronJob", schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}},
	{"DaemonSet", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}},
	{"Job", schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}},
	{replicaSetKind, schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}},
	{"ReplicationController", schema.GroupVersionResource{Version: "v1", Resource: "replicationcontrollers"}},
}

// findUnsupportedKind returns the exact supported lookup for a diagnostic kind.
func findUnsupportedKind(apiVersion, kind string) (unsupportedKind, bool) {
	for _, entry := range unsupportedKinds {
		if entry.kind == kind && entry.resource.GroupVersion().String() == apiVersion {
			return entry, true
		}
	}
	return unsupportedKind{}, false
}

// workload converts the controller's current pod template and owner metadata
// for use by the same claim-qualification rules as the inventory.
func (k unsupportedKind) workload(obj *unstructured.Unstructured) (workload, error) {
	work := workload{
		ref: ResourceRef{Kind: k.kind, Name: obj.GetName()},
		meta: metav1.ObjectMeta{
			Name: obj.GetName(), Namespace: obj.GetNamespace(), UID: obj.GetUID(),
			Labels: obj.GetLabels(), Annotations: obj.GetAnnotations(), OwnerReferences: obj.GetOwnerReferences(),
		},
	}
	path := []string{"spec", "template"}
	if k.kind == "CronJob" {
		path = []string{"spec", "jobTemplate", "spec", "template"}
	}
	template, found, err := unstructured.NestedMap(obj.Object, path...)
	if err == nil && found {
		err = runtime.DefaultUnstructuredConverter.FromUnstructured(template, &work.template)
	}
	if err != nil {
		return workload{}, fmt.Errorf("read pod template of %s %q: %w", k.kind, work.ref.Name, err)
	}
	return work, nil
}

// collectUnsupported checks built-in unsupported controllers for migration
// candidates and leaves the inventory claims to the regular workload pass.
func (q *query) collectUnsupported(owners []ownerCandidate) error {
	for _, kind := range unsupportedKinds {
		list, err := q.reader.ces.Resource(kind.resource).Namespace(q.namespace).List(q.ctx, metav1.ListOptions{})
		if err != nil {
			return fmt.Errorf("list %s workloads in namespace %q: %w", kind.kind, q.namespace, err)
		}
		slices.SortFunc(list.Items, func(a, b unstructured.Unstructured) int {
			return strings.Compare(a.GetName(), b.GetName())
		})
		for i := range list.Items {
			item := &list.Items[i]
			parent := metav1.GetControllerOf(item)
			// Deployments and CronJobs own the current templates. Their child
			// controllers may retain old volumes or duplicate a finding.
			if (kind.kind == replicaSetKind && appController(parent, deploymentKind)) ||
				(kind.kind == "Job" && cronJobController(parent)) {
				continue
			}
			work, err := kind.workload(item)
			if err != nil {
				return err
			}
			if err := q.collect(work, owners, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// cronJobController recognizes the batch/v1 parent of a scheduled Job.
func cronJobController(ref *metav1.OwnerReference) bool {
	return ref != nil && ref.APIVersion == "batch/v1" && ref.Kind == "CronJob"
}

// unsupportedPodWorkload follows a pod's controller for a diagnostic lookup.
// For scheduled Jobs, the CronJob provides the current workload template.
func (r *reader) unsupportedPodWorkload(ctx context.Context, pod *corev1.Pod, ref *metav1.OwnerReference) (*workload, error) {
	if ref == nil {
		return nil, nil
	}
	kind, known := findUnsupportedKind(ref.APIVersion, ref.Kind)
	if !known {
		return nil, nil
	}
	obj, err := r.readUnsupportedController(ctx, pod.Namespace, kind, ref)
	if err != nil {
		return nil, fmt.Errorf("resolve controller of Pod %q: %w", pod.Name, err)
	}
	if parent := metav1.GetControllerOf(obj); kind.kind == "Job" && cronJobController(parent) {
		kind, _ = findUnsupportedKind(parent.APIVersion, parent.Kind)
		obj, err = r.readUnsupportedController(ctx, pod.Namespace, kind, parent)
		if err != nil {
			return nil, fmt.Errorf("resolve CronJob for Pod %q: %w", pod.Name, err)
		}
	}
	work, err := kind.workload(obj)
	if err != nil {
		return nil, err
	}
	return &work, nil
}

// readUnsupportedController checks the UID before trusting a controller's template.
func (r *reader) readUnsupportedController(ctx context.Context, namespace string, kind unsupportedKind, ref *metav1.OwnerReference) (*unstructured.Unstructured, error) {
	obj, err := r.ces.Resource(kind.resource).Namespace(namespace).Get(ctx, ref.Name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read %s %q: %w", kind.kind, ref.Name, err)
	}
	if obj.GetUID() != ref.UID {
		return nil, fmt.Errorf("%s %q UID does not match the controller reference", kind.kind, ref.Name)
	}
	return obj, nil
}
