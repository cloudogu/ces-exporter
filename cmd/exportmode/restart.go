package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/cloudogu/ces-exporter/discovery"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func restart(ctx context.Context, kubeconfig, kubeContext, namespace string, stdout io.Writer) error {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	config := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: kubeContext})
	restConfig, err := config.ClientConfig()
	if err != nil {
		return fmt.Errorf("load Kubernetes client configuration: %w", err)
	}
	if namespace == "" {
		namespace, _, err = config.Namespace()
		if err != nil {
			return fmt.Errorf("resolve Kubernetes namespace: %w", err)
		}
	}
	scheme := runtime.NewScheme()
	schemeBuilder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme)
	if err := schemeBuilder.AddToScheme(scheme); err != nil {
		return fmt.Errorf("register discovery resource types: %w", err)
	}
	resources, err := client.New(restConfig, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create Kubernetes client: %w", err)
	}
	return restartPods(ctx, resources, namespace, stdout)
}

func restartPods(ctx context.Context, resources client.Client, namespace string, stdout io.Writer) error {
	// Capture UIDs before discovery so a replacement with the same name is safe.
	var pods corev1.PodList
	if err := resources.List(ctx, &pods, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("list original Pods in namespace %q: %w", namespace, err)
	}
	originals := make(map[string]*corev1.Pod, len(pods.Items))
	for i := range pods.Items {
		pod := &pods.Items[i]
		originals[pod.Name] = pod
	}

	inventory, err := discovery.New(resources).Inventory(ctx, namespace)
	if err != nil {
		return fmt.Errorf("discover export Pods in namespace %q: %w", namespace, err)
	}
	selected := make(map[string]struct{})
	for _, claim := range inventory.Claims {
		for _, workload := range claim.Workloads {
			for _, name := range workload.PodNames {
				selected[name] = struct{}{}
			}
		}
	}
	if len(selected) == 0 {
		_, err := fmt.Fprintf(stdout, "No Pods selected by inventory in namespace %s\n", namespace)
		return err
	}

	var failures []error
	for _, name := range slices.Sorted(maps.Keys(selected)) {
		pod := originals[name]
		if pod == nil || pod.UID == "" {
			failures = append(failures, fmt.Errorf("Pod %s/%s changed since the initial listing", namespace, name))
			continue
		}
		err := resources.Delete(ctx, pod, client.Preconditions{UID: &pod.UID})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("delete Pod %s/%s: %w", namespace, name, err))
			continue
		}
		if _, err := fmt.Fprintf(stdout, "Pod %s/%s deleted\n", namespace, name); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
