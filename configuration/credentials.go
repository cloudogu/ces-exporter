package configuration

import (
	"context"
	"slices"

	"github.com/cloudogu/ces-exporter/discovery"
	serviceaccountv2 "github.com/cloudogu/k8s-serviceaccount-lib/v2/api/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Index all requests, including foreign consumers. An owner label on a Secret
// must never override a conflicting request or its controller reference.
type credentialRequests struct {
	byName   map[string]*serviceaccountv2.ServiceAccountRequest
	bySecret map[string][]*serviceaccountv2.ServiceAccountRequest
}

func (r *OwnerConfigurationReader) resolveCredentials(ctx context.Context, owner configurationOwner, secrets map[string]corev1.Secret) error {
	var list serviceaccountv2.ServiceAccountRequestList
	if err := r.resources.List(ctx, &list, client.InNamespace(r.namespace)); err != nil {
		return err
	}

	requests := credentialRequests{
		byName:   make(map[string]*serviceaccountv2.ServiceAccountRequest),
		bySecret: make(map[string][]*serviceaccountv2.ServiceAccountRequest),
	}
	for i := range list.Items {
		request := &list.Items[i]
		requests.byName[request.Name] = request
		if ref := request.Status.SecretRef; ref != nil && ref.Name != "" {
			requests.bySecret[ref.Name] = append(requests.bySecret[ref.Name], request)
		}
	}

	for name, claims := range requests.bySecret {
		if !slices.ContainsFunc(claims, owner.possibleConsumer) {
			continue
		}
		if err := r.readCredentialSecret(ctx, name, secrets); err != nil {
			return err
		}
	}

	for name, secret := range secrets {
		include, err := requests.validateSecret(owner, &secret)
		if err != nil {
			return err
		}
		if !include {
			delete(secrets, name)
		}
	}
	return nil
}

func consumerOf(request *serviceaccountv2.ServiceAccountRequest) configurationOwner {
	owner := configurationOwner{name: request.Spec.Consumer}
	switch request.Spec.ConsumerType {
	case serviceaccountv2.DoguConsumerType:
		owner.kind = discovery.OwnerDogu
	case serviceaccountv2.ComponentConsumerType:
		owner.kind = discovery.OwnerComponent
	}
	return owner
}

// Resolve an unknown consumer type with the requested name so that an
// in-scope Secret with ambiguous ownership fails the export.
func (o configurationOwner) possibleConsumer(request *serviceaccountv2.ServiceAccountRequest) bool {
	consumer := consumerOf(request)
	return consumer == o || (consumer.kind == "" && consumer.name == o.name)
}

func (r *OwnerConfigurationReader) readCredentialSecret(ctx context.Context, name string, secrets map[string]corev1.Secret) error {
	var secret corev1.Secret
	err := r.resources.Get(ctx, client.ObjectKey{Namespace: r.namespace, Name: name}, &secret)
	if apierrors.IsNotFound(err) {
		delete(secrets, name)
		return nil
	}
	if err != nil {
		return err
	}
	secrets[name] = secret
	return nil
}

func (r credentialRequests) validateSecret(owner configurationOwner, secret *corev1.Secret) (bool, error) {
	if owner.conflicts(secret.Labels) {
		return false, ErrConfigurationOwnership
	}
	controller := metav1.GetControllerOfNoCopy(secret)
	claims := r.bySecret[secret.Name]
	if !isRequestController(controller) {
		if len(claims) > 0 {
			return false, ErrConfigurationOwnership
		}
		return true, nil
	}

	request := r.byName[controller.Name]
	if request == nil || request.UID == "" || controller.UID != request.UID || consumerOf(request) != owner {
		return false, ErrConfigurationOwnership
	}
	// A pending request may already control a labeled Secret. Wait for the
	// operator to confirm its name in status before exporting it.
	if len(claims) == 0 && (request.Status.SecretRef == nil || request.Status.SecretRef.Name == "") {
		return false, nil
	}
	if len(claims) != 1 || claims[0] != request {
		return false, ErrConfigurationOwnership
	}
	return true, nil
}

func isRequestController(ref *metav1.OwnerReference) bool {
	if ref == nil || ref.Kind != "ServiceAccountRequest" {
		return false
	}
	version, err := schema.ParseGroupVersion(ref.APIVersion)
	return err == nil && version.Group == serviceaccountv2.GroupVersion.Group && version.Version != ""
}
