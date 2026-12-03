package discovery

import (
	"context"
	"fmt"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const (
	cronJobKind               = "CronJob"
	daemonSetKind             = "DaemonSet"
	jobKind                   = "Job"
	replicationControllerKind = "ReplicationController"
)

type unsupportedKind struct {
	apiVersion string
	kind       string
}

var unsupportedKinds = []unsupportedKind{
	{batchv1.SchemeGroupVersion.String(), cronJobKind},
	{appsv1.SchemeGroupVersion.String(), daemonSetKind},
	{batchv1.SchemeGroupVersion.String(), jobKind},
	{appsv1.SchemeGroupVersion.String(), replicaSetKind},
	{corev1.SchemeGroupVersion.String(), replicationControllerKind},
}

func findUnsupportedKind(apiVersion, kind string) (unsupportedKind, bool) {
	ref := unsupportedKind{apiVersion, kind}
	return ref, slices.Contains(unsupportedKinds, ref)
}

type workloadClient struct {
	list func(context.Context) ([]workload, error)
	get  func(context.Context, string) (workload, error)
}

type typedWorkloadClient[P, L any] interface {
	List(context.Context, metav1.ListOptions) (*L, error)
	Get(context.Context, string, metav1.GetOptions) (P, error)
}

// diagnosticClient adapts typed controller reads to the shared workload representation.
func diagnosticClient[T, L any, P interface {
	*T
	metav1.ObjectMetaAccessor
}](client typedWorkloadClient[P, L], kind string, items func(*L) []T, template func(P) corev1.PodTemplateSpec) workloadClient {
	toWorkload := func(obj P) workload {
		meta := obj.GetObjectMeta()
		return workload{
			ref: ResourceRef{Kind: kind, Name: meta.GetName()},
			meta: metav1.ObjectMeta{
				Name: meta.GetName(), Namespace: meta.GetNamespace(), UID: meta.GetUID(),
				Labels: meta.GetLabels(), Annotations: meta.GetAnnotations(), OwnerReferences: meta.GetOwnerReferences(),
			},
			template: template(obj),
		}
	}
	return workloadClient{
		list: func(ctx context.Context) ([]workload, error) {
			result, err := client.List(ctx, metav1.ListOptions{})
			if err != nil {
				return nil, err
			}
			objects := items(result)
			workloads := make([]workload, 0, len(objects))
			for i := range objects {
				workloads = append(workloads, toWorkload(&objects[i]))
			}
			return workloads, nil
		},
		get: func(ctx context.Context, name string) (workload, error) {
			result, err := client.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return workload{}, err
			}
			return toWorkload(result), nil
		},
	}
}

func (r *reader) diagnosticClient(namespace string, kind unsupportedKind) workloadClient {
	switch kind.kind {
	case cronJobKind:
		return diagnosticClient(r.kube.BatchV1().CronJobs(namespace), kind.kind,
			func(list *batchv1.CronJobList) []batchv1.CronJob { return list.Items },
			func(job *batchv1.CronJob) corev1.PodTemplateSpec { return job.Spec.JobTemplate.Spec.Template })
	case daemonSetKind:
		return diagnosticClient(r.kube.AppsV1().DaemonSets(namespace), kind.kind,
			func(list *appsv1.DaemonSetList) []appsv1.DaemonSet { return list.Items },
			func(set *appsv1.DaemonSet) corev1.PodTemplateSpec { return set.Spec.Template })
	case jobKind:
		return diagnosticClient(r.kube.BatchV1().Jobs(namespace), kind.kind,
			func(list *batchv1.JobList) []batchv1.Job { return list.Items },
			func(job *batchv1.Job) corev1.PodTemplateSpec { return job.Spec.Template })
	case replicaSetKind:
		return diagnosticClient(r.kube.AppsV1().ReplicaSets(namespace), kind.kind,
			func(list *appsv1.ReplicaSetList) []appsv1.ReplicaSet { return list.Items },
			func(set *appsv1.ReplicaSet) corev1.PodTemplateSpec { return set.Spec.Template })
	case replicationControllerKind:
		return diagnosticClient(r.kube.CoreV1().ReplicationControllers(namespace), kind.kind,
			func(list *corev1.ReplicationControllerList) []corev1.ReplicationController { return list.Items },
			func(rc *corev1.ReplicationController) corev1.PodTemplateSpec {
				return ptr.Deref(rc.Spec.Template, corev1.PodTemplateSpec{})
			})
	default:
		panic("unknown diagnostic workload kind: " + kind.kind)
	}
}

// collectUnsupported checks unsupported controllers for migration candidates.
func (q *query) collectUnsupported(owners []ownerCandidate) error {
	for _, kind := range unsupportedKinds {
		workloads, err := q.reader.diagnosticClient(q.namespace, kind).list(q.ctx)
		if err != nil {
			return fmt.Errorf("list %s workloads in namespace %q: %w", kind.kind, q.namespace, err)
		}
		slices.SortFunc(workloads, func(a, b workload) int {
			return strings.Compare(a.ref.Name, b.ref.Name)
		})
		for _, work := range workloads {
			parent := metav1.GetControllerOf(&work.meta)
			// Child controllers may retain old volumes or duplicate a finding.
			if (kind.kind == replicaSetKind && appController(parent, deploymentKind)) ||
				(kind.kind == jobKind && cronJobController(parent)) {
				continue
			}
			if err := q.collect(work, owners, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func cronJobController(ref *metav1.OwnerReference) bool {
	return ref != nil && ref.APIVersion == batchv1.SchemeGroupVersion.String() && ref.Kind == cronJobKind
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
	work, err := r.readUnsupportedController(ctx, pod.Namespace, kind, ref)
	if err != nil {
		return nil, fmt.Errorf("resolve controller of Pod %q: %w", pod.Name, err)
	}
	if parent := metav1.GetControllerOf(&work.meta); kind.kind == jobKind && cronJobController(parent) {
		kind, _ = findUnsupportedKind(parent.APIVersion, parent.Kind)
		work, err = r.readUnsupportedController(ctx, pod.Namespace, kind, parent)
		if err != nil {
			return nil, fmt.Errorf("resolve CronJob for Pod %q: %w", pod.Name, err)
		}
	}
	return &work, nil
}

// readUnsupportedController checks the UID before trusting a controller's template.
func (r *reader) readUnsupportedController(ctx context.Context, namespace string, kind unsupportedKind, ref *metav1.OwnerReference) (workload, error) {
	work, err := r.diagnosticClient(namespace, kind).get(ctx, ref.Name)
	if err != nil {
		return workload{}, fmt.Errorf("read %s %q: %w", kind.kind, ref.Name, err)
	}
	if work.meta.UID != ref.UID {
		return workload{}, fmt.Errorf("%s %q UID does not match the controller reference", kind.kind, ref.Name)
	}
	return work, nil
}
