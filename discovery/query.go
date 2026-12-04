package discovery

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v3/api/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// query accumulates claims and caches cluster reads for one namespace or pod
// lookup. Methods receive the request context for API reads. Callers discard
// the query state on required read or validation failures.
type query struct {
	reader     *reader
	namespace  string
	claims     map[string]*Claim
	pvcs       map[string]*corev1.PersistentVolumeClaim
	pvcsListed bool
	releases   map[string]releaseManifest
}

// newQuery creates empty caches and claim state for a discovery in namespace.
func (r *reader) newQuery(namespace string) *query {
	return &query{
		reader:    r,
		namespace: namespace,
		claims:    map[string]*Claim{},
		pvcs:      map[string]*corev1.PersistentVolumeClaim{},
		releases:  map[string]releaseManifest{},
	}
}

// collect resolves a workload's owner before following its claim references.
// For V2 it checks the data PVC named by the owner CR. When pod is set,
// collection is limited to claims that pod uses. It uses ctx for API reads
// and returns read and validation failures.
func (q *query) collect(ctx context.Context, work workload, owners []ownerCandidate, pod *corev1.Pod) error {
	if len(work.claimTemplates) == 0 && !hasClaimVolumes(work.template.Spec.Volumes) {
		return nil
	}
	owner, err := q.workloadOwner(ctx, work, owners)
	if err != nil || owner == nil {
		return err
	}
	podClaims := map[string]bool{}
	if pod != nil {
		for _, volume := range pod.Spec.Volumes {
			if claim := volume.PersistentVolumeClaim; claim != nil {
				podClaims[claim.ClaimName] = true
			}
		}
	}
	referenced := map[string]bool{}
	// Use the current workload template as the source of truth. A pod from
	// an older ReplicaSet can carry references that no longer belong to it.
	for _, volume := range work.template.Spec.Volumes {
		claim := volume.PersistentVolumeClaim
		if claim == nil || referenced[claim.ClaimName] || (pod != nil && !podClaims[claim.ClaimName]) {
			continue
		}
		// The Dogu CR identifies the V2 data PVC even if its workload
		// mounts additional claims.
		if owner.Category == DoguV2 && claim.ClaimName != owner.Name {
			continue
		}
		referenced[claim.ClaimName] = true
		if err := q.collectExplicitClaim(ctx, *owner, work, claim.ClaimName); err != nil {
			return err
		}
	}
	if owner.Category == DoguV2 {
		return nil
	}
	for _, template := range work.claimTemplates {
		if err := q.collectTemplateClaims(ctx, *owner, work, template, pod, podClaims); err != nil {
			return err
		}
	}
	return nil
}

// workloadOwner returns the unique owner among the selected candidates or nil
// if none matches. It uses ctx for Helm reads and propagates lookup errors.
// Ambiguous matches return ErrConflictingOwnership.
func (q *query) workloadOwner(ctx context.Context, work workload, owners []ownerCandidate) (*ownerCandidate, error) {
	var owner *ownerCandidate
	for i := range owners {
		candidate := &owners[i]
		var matches bool
		var err error
		switch candidate.Category {
		case DoguV2:
			matches = candidate.ownsV2Workload(work)
		case DoguV3:
			matches = candidate.ownsV3Workload(work)
		case Component:
			matches, err = q.ownsComponentWorkload(ctx, *candidate, work)
		}
		if err != nil {
			return nil, err
		}
		if matches {
			if owner != nil {
				return nil, fmt.Errorf("%w: %s %q matches %s %q and %s %q",
					ErrConflictingOwnership, work.ref.Kind, work.ref.Name, owner.Category, owner.Name, candidate.Category, candidate.Name)
			}
			owner = candidate
		}
	}
	return owner, nil
}

// collectExplicitClaim validates a workload PVC reference against its owner's
// category rules. A V2 caller must supply the PVC named by the Dogu CR.
// It uses ctx to read PVCs and Helm releases, and returns errors for missing
// expected claims, failed reads, and failed validation.
func (q *query) collectExplicitClaim(ctx context.Context, owner ownerCandidate, work workload, name string) error {
	var declaredBackupScope bool
	if owner.Category != DoguV2 {
		// A mount can point to an existingClaim. Require a release declaration
		// before treating the reference as an expected migration claim.
		marked, declared, err := q.releaseClaim(ctx, work, name)
		if err != nil || !declared {
			return err
		}
		declaredBackupScope = marked
	}
	pvc, err := q.getPVC(ctx, name)
	if err != nil {
		return fmt.Errorf("%s %q volume references PVC %q: %w", work.ref.Kind, work.ref.Name, name, err)
	}
	if pvc == nil {
		// In the absence of a component PVC, the manifest provides the
		// evidence that the claim is expected to be in migration scope.
		if owner.Category == Component && !declaredBackupScope {
			return nil
		}
		return missingClaim(owner, work, name)
	}
	return q.addClaim(owner, work, pvc, nil)
}

// missingClaim wraps ErrMissingClaim with the owner, workload, and PVC name.
func missingClaim(owner ownerCandidate, work workload, name string) error {
	return fmt.Errorf("%w: %s %q requires PVC %q for %s %q",
		ErrMissingClaim, work.ref.Kind, work.ref.Name, name, owner.Category, owner.Name)
}

// collectTemplateClaims resolves a V3 or Component StatefulSet claim template
// to existing ordinal-specific PVCs and checks the expected replica range.
// A pod query checks only the ordinal and claim referenced by that pod.
// It uses ctx for PVC reads and returns errors for missing expected claims,
// failed reads, and failed validation.
func (q *query) collectTemplateClaims(ctx context.Context, owner ownerCandidate, work workload, template corev1.PersistentVolumeClaim, pod *corev1.Pod, podClaims map[string]bool) error {
	prefix := template.Name + "-" + work.ref.Name + "-"
	if pod != nil {
		name, ordinal, ok := work.podTemplateClaim(template.Name, pod.Name)
		if !ok || !podClaims[name] {
			return nil
		}
		pvc, err := q.getPVC(ctx, name)
		if err != nil {
			return fmt.Errorf("%s %q claim template %q: %w", work.ref.Kind, work.ref.Name, template.Name, err)
		}
		if pvc == nil {
			if _, marked := template.Labels[backupScopeLabel]; owner.Category == Component && !marked {
				return nil
			}
			return missingClaim(owner, work, name)
		}
		return q.addClaim(owner, work, pvc, &ordinal)
	}
	if err := q.listPVCs(ctx); err != nil {
		return fmt.Errorf("%s %q claim template %q: %w", work.ref.Kind, work.ref.Name, template.Name, err)
	}
	// Include retained PVCs outside the desired range. Only the desired
	// ordinals are checked for missing claims.
	replicasFound := int64(0)
	for name, pvc := range q.pvcs {
		if pvc == nil {
			continue
		}
		ordinal, ok := claimOrdinal(name, prefix)
		if !ok {
			continue
		}
		if ordinal >= work.start && int64(ordinal) < int64(work.start)+int64(work.replicas) {
			replicasFound++
		}
		if err := q.addClaim(owner, work, pvc, &ordinal); err != nil {
			return err
		}
	}
	// An absent component PVC is in scope only if its template declares
	// the migration marker.
	if _, marked := template.Labels[backupScopeLabel]; owner.Category == Component && !marked {
		return nil
	}
	if replicasFound == int64(work.replicas) {
		return nil
	}
	for ordinal := int64(work.start); ordinal < int64(work.start)+int64(work.replicas); ordinal++ {
		name := prefix + strconv.FormatInt(ordinal, 10)
		if q.pvcs[name] == nil {
			return missingClaim(owner, work, name)
		}
	}
	return nil
}

// podTemplateClaim returns the claim name and ordinal when the pod's name
// identifies a replica of the StatefulSet that owns the template.
func (w workload) podTemplateClaim(templateName, podName string) (string, int32, bool) {
	name := templateName + "-" + podName
	ordinal, ok := claimOrdinal(name, templateName+"-"+w.ref.Name+"-")
	return name, ordinal, ok
}

// claimOrdinal parses a canonical, nonnegative ordinal following a claim prefix.
func claimOrdinal(name, prefix string) (int32, bool) {
	suffix, found := strings.CutPrefix(name, prefix)
	if !found {
		return 0, false
	}
	ordinal, err := strconv.ParseInt(suffix, 10, 32)
	return int32(ordinal), err == nil && ordinal >= 0 && strconv.FormatInt(ordinal, 10) == suffix
}

// listPVCs uses ctx to load namespace PVCs into the query cache on the first
// successful call. It returns API read failures without marking the cache complete.
func (q *query) listPVCs(ctx context.Context) error {
	if q.pvcsListed {
		return nil
	}
	list, err := q.reader.kube.CoreV1().PersistentVolumeClaims(q.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list PVCs in namespace %q: %w", q.namespace, err)
	}
	for i := range list.Items {
		q.pvcs[list.Items[i].Name] = &list.Items[i]
	}
	q.pvcsListed = true
	return nil
}

// getPVC returns a cached PVC or fetches it using ctx. A nil PVC with no error
// means the claim was absent. Other API read failures are returned.
func (q *query) getPVC(ctx context.Context, name string) (*corev1.PersistentVolumeClaim, error) {
	if pvc, ok := q.pvcs[name]; ok || q.pvcsListed {
		return pvc, nil
	}
	pvc, err := q.reader.kube.CoreV1().PersistentVolumeClaims(q.namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		q.pvcs[name] = nil
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get PVC %s/%s: %w", q.namespace, name, err)
	}
	q.pvcs[name] = pvc
	return pvc, nil
}

// validateClaimLabels checks that any ownership labels agree with the
// established owner and returns ErrConflictingOwnership on disagreement.
func (o ownerCandidate) validateClaimLabels(pvc *corev1.PersistentVolumeClaim) error {
	for _, label := range []struct {
		key       string
		ownerType OwnerType
	}{
		{doguNameLabel, OwnerDogu},
		{doguv2.DoguLabelName, OwnerDogu},
		{componentv1.ComponentNameLabelKey, OwnerComponent},
	} {
		if value, present := pvc.Labels[label.key]; present && (label.ownerType != o.Type || !o.matches(value)) {
			return fmt.Errorf("%w: PVC %q belongs to %s %q but has label %s=%q",
				ErrConflictingOwnership, pvc.Name, o.Category, o.Name, label.key, value)
		}
	}
	return nil
}

// addClaim applies category-specific selection and validates the selected PVC.
// A V2 caller must have matched the PVC name to the Dogu CR. It records
// qualifying workload references and returns ownership or block-mode errors.
func (q *query) addClaim(owner ownerCandidate, work workload, pvc *corev1.PersistentVolumeClaim, ordinal *int32) error {
	var selected bool
	var err error
	switch owner.Category {
	case DoguV2:
		selected, err = true, owner.validateClaimLabels(pvc)
	case DoguV3:
		selected, err = owner.selectV3Claim(pvc)
	case Component:
		selected, err = owner.selectComponentClaim(pvc)
	}
	if err != nil || !selected {
		return err
	}
	if ordinal == nil && owner.Category != DoguV2 {
		// Check the selected standalone claim against the release. Generated
		// claims have StatefulSet template provenance instead.
		expectedRelease := work.meta.Annotations[helmReleaseName]
		actualRelease := pvc.Annotations[helmReleaseName]
		actualNamespace := pvc.Annotations[helmReleaseNamespace]
		if (actualRelease != "" && actualRelease != expectedRelease) || (actualNamespace != "" && actualNamespace != q.namespace) {
			return fmt.Errorf("%w: PVC %q is declared by release %s/%s but has release annotations %s/%s",
				ErrConflictingOwnership, pvc.Name, q.namespace, expectedRelease, actualNamespace, actualRelease)
		}
	}
	key := ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: pvc.Name}
	if ordinal != nil {
		// Name matching finds retained StatefulSet claims. If Kubernetes also
		// recorded the owning StatefulSet, its identity must agree.
		for _, ref := range pvc.OwnerReferences {
			if ref.Kind == statefulSetKind && ref.APIVersion == "apps/v1" && (ref.Name != work.ref.Name || ref.UID != work.meta.UID) {
				return fmt.Errorf("%w: PVC %q matches claim template of StatefulSet %q but references StatefulSet %q (UID %q)",
					ErrConflictingOwnership, pvc.Name, work.ref.Name, ref.Name, ref.UID)
			}
		}
	}
	claim, err := q.inventoryClaim(key, pvc)
	if err != nil {
		return fmt.Errorf("%s %q: %w", work.ref.Kind, work.ref.Name, err)
	}
	for i := range claim.Workloads {
		if claim.Workloads[i].Workload == work.ref {
			if ordinal != nil {
				claim.Workloads[i].Ordinal = ordinal
			}
			return nil
		}
	}
	claim.Workloads = append(claim.Workloads, ClaimWorkload{Workload: work.ref, DesiredReplicas: work.replicas, Ordinal: ordinal})
	return nil
}

// inventoryClaim returns the existing entry for a file-backed PVC or creates
// one with an empty workload list. It rejects conflicting ownership and block mode.
func (q *query) inventoryClaim(key ClaimKey, pvc *corev1.PersistentVolumeClaim) (*Claim, error) {
	if pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode == corev1.PersistentVolumeBlock {
		return nil, fmt.Errorf("%w: PVC %q for %s %q", ErrUnsupportedBlockPVC, pvc.Name, key.OwnerType, key.OwnerName)
	}
	if claim := q.claims[key.PVCName]; claim != nil {
		if claim.ClaimKey != key {
			return nil, fmt.Errorf("%w: PVC %q is claimed by %s %q and %s %q",
				ErrConflictingOwnership, key.PVCName, claim.OwnerType, claim.OwnerName, key.OwnerType, key.OwnerName)
		}
		return claim, nil
	}
	claim := &Claim{ClaimKey: key, Workloads: []ClaimWorkload{}}
	q.claims[key.PVCName] = claim
	return claim, nil
}
