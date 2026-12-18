package configuration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/cloudogu/ces-exporter/discovery"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	ErrOwnerUnavailable       = errors.New("configuration owner is missing or unsupported")
	ErrConfigurationOwnership = errors.New("conflicting configuration ownership")
)

// OwnerConfiguration projects the migration data of one eligible owner.
type OwnerConfiguration struct {
	Resources  []ConfigurationResource `json:"resources"`
	DoguValues *DoguValues             `json:"doguValues,omitempty"`
}

// DoguValues preserves JSON numbers and distinguishes missing fields from empty objects.
type DoguValues struct {
	Values       json.RawMessage   `json:"values,omitempty"`
	MappedValues map[string]string `json:"mappedValues,omitzero"`
}

// ConfigurationResource contains only the data the importer needs. ConfigMaps
// always have binaryData and Secrets always have a type, including empty values.
type ConfigurationResource struct {
	discovery.ResourceRef
	Data       map[string]string  `json:"data"`
	BinaryData map[string]string  `json:"binaryData,omitzero"`
	Type       *corev1.SecretType `json:"type,omitempty"`
}

// OwnerConfigurationReader reads configuration independently of PVC discovery.
type OwnerConfigurationReader struct {
	namespace string
	resources client.Reader
}

// NewOwnerConfigurationReader limits all resource reads to namespace.
func NewOwnerConfigurationReader(namespace string, resources client.Reader) *OwnerConfigurationReader {
	return &OwnerConfigurationReader{namespace: namespace, resources: resources}
}

type configurationOwner struct {
	kind discovery.OwnerType
	name string
}

// Read returns the complete configuration or an error without partial data.
func (r *OwnerConfigurationReader) Read(ctx context.Context, kind discovery.OwnerType, name string) (OwnerConfiguration, error) {
	if r.namespace == "" {
		return OwnerConfiguration{}, errors.New("owner configuration requires a namespace")
	}
	if !kind.Valid() || name == "" {
		return OwnerConfiguration{}, ErrOwnerUnavailable
	}
	owner := configurationOwner{kind: kind, name: name}
	values, err := r.readOwner(ctx, owner)
	if err != nil {
		return OwnerConfiguration{}, err
	}
	configMaps, secrets, err := r.regularResources(ctx, owner)
	if err != nil {
		return OwnerConfiguration{}, err
	}
	if err := r.resolveCredentials(ctx, owner, secrets); err != nil {
		return OwnerConfiguration{}, err
	}
	return projectConfiguration(values, configMaps, secrets), nil
}

func (r *OwnerConfigurationReader) readOwner(ctx context.Context, owner configurationOwner) (*DoguValues, error) {
	key := client.ObjectKey{Namespace: r.namespace, Name: owner.name}
	if owner.kind == discovery.OwnerDogu {
		var dogu doguv3.Dogu
		if err := r.resources.Get(ctx, key, &dogu); err != nil {
			return nil, ownerReadError(err)
		}
		if dogu.Spec.DoguApiVersion != doguv3.DoguApiVersionV3 {
			return nil, ErrOwnerUnavailable
		}
		return &DoguValues{
			Values:       dogu.Spec.Values.Raw,
			MappedValues: dogu.Spec.MappedValues,
		}, nil
	}

	var component componentv1.Component
	if err := r.resources.Get(ctx, key, &component); err != nil {
		return nil, ownerReadError(err)
	}
	if component.Labels[discovery.StatefulComponentLabel] != "true" {
		return nil, ErrOwnerUnavailable
	}
	return nil, nil
}

func ownerReadError(err error) error {
	if apierrors.IsNotFound(err) {
		return ErrOwnerUnavailable
	}
	return err
}

func (r *OwnerConfigurationReader) regularResources(ctx context.Context, owner configurationOwner) ([]corev1.ConfigMap, map[string]corev1.Secret, error) {
	secrets := make(map[string]corev1.Secret)
	// A valid CR name can be too long for a label. Such an owner can still
	// have credentials through a ServiceAccountRequest.
	if len(validation.IsValidLabelValue(owner.name)) != 0 {
		return nil, secrets, nil
	}

	options := &client.ListOptions{Namespace: r.namespace}
	client.MatchingLabels{owner.labelKey(): owner.name}.ApplyToList(options)
	if owner.kind == discovery.OwnerComponent {
		client.HasLabels{discovery.BackupScopeLabel}.ApplyToList(options)
	}

	var configMaps corev1.ConfigMapList
	if err := r.resources.List(ctx, &configMaps, options); err != nil {
		return nil, nil, err
	}
	selected := make([]corev1.ConfigMap, 0, len(configMaps.Items))
	for _, configMap := range configMaps.Items {
		if !options.LabelSelector.Matches(labels.Set(configMap.Labels)) {
			continue
		}
		if owner.conflicts(configMap.Labels) {
			return nil, nil, ErrConfigurationOwnership
		}
		selected = append(selected, configMap)
	}

	var listedSecrets corev1.SecretList
	if err := r.resources.List(ctx, &listedSecrets, options); err != nil {
		return nil, nil, err
	}
	for _, secret := range listedSecrets.Items {
		if options.LabelSelector.Matches(labels.Set(secret.Labels)) {
			secrets[secret.Name] = secret
		}
	}
	return selected, secrets, nil
}

func (o configurationOwner) labelKey() string {
	if o.kind == discovery.OwnerDogu {
		return doguv3.DoguLabelName
	}
	return componentv1.ComponentNameLabelKey
}

func (o configurationOwner) conflicts(labels map[string]string) bool {
	key := o.labelKey()
	for _, label := range []string{doguv3.DoguLabelName, componentv1.ComponentNameLabelKey} {
		if value, present := labels[label]; present && (label != key || value != o.name) {
			return true
		}
	}
	return false
}

func projectConfiguration(values *DoguValues, configMaps []corev1.ConfigMap, secrets map[string]corev1.Secret) OwnerConfiguration {
	result := OwnerConfiguration{Resources: make([]ConfigurationResource, 0, len(configMaps)+len(secrets)), DoguValues: values}
	slices.SortFunc(configMaps, func(a, b corev1.ConfigMap) int { return strings.Compare(a.Name, b.Name) })
	for _, configMap := range configMaps {
		data := configMap.Data
		if data == nil {
			data = map[string]string{}
		}
		result.Resources = append(result.Resources, ConfigurationResource{
			ResourceRef: discovery.ResourceRef{Name: configMap.Name, Kind: "ConfigMap"},
			Data:        data,
			BinaryData:  base64Data(configMap.BinaryData),
		})
	}
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		secret := secrets[name]
		result.Resources = append(result.Resources, ConfigurationResource{
			ResourceRef: discovery.ResourceRef{Name: name, Kind: "Secret"},
			Type:        ptr.To(secret.Type),
			Data:        base64Data(secret.Data),
		})
	}
	return result
}

func base64Data(data map[string][]byte) map[string]string {
	encoded := make(map[string]string, len(data))
	for key, bytes := range data {
		encoded[key] = base64.StdEncoding.EncodeToString(bytes)
	}
	return encoded
}
