// Package discoverycli provides the local command-line interface for testing PVC discovery.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/cloudogu/ces-exporter/discovery"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// options holds the Kubernetes target, scope, and output format of one read-only query.
type options struct {
	kubeconfig string
	context    string
	namespace  string
	podName    string
	format     string
	categories []discovery.Category
}

// Run executes one query through the public discovery library. It writes the
// claims or pod volumes to stdout as JSON, YAML, or a table. Configuration,
// query, encoding, and write failures are returned to the caller.
func Run(ctx context.Context, args []string, stdout io.Writer) error {
	opts, err := parseOptions(args, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to parse cli options: %w", err)
	}

	client, core, namespace, err := clusterDiscovery(opts)
	if err != nil {
		return fmt.Errorf("failed to create cluster discovery: %w", err)
	}
	if opts.podName != "" {
		pod, err := core.Pods(namespace).Get(ctx, opts.podName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("get pod %q in namespace %q: %w", opts.podName, namespace, err)
		}
		result, err := client.ResolvePod(ctx, pod, opts.categories...)
		if err != nil {
			return fmt.Errorf("resolve pod %q in namespace %q: %w", pod.Name, namespace, err)
		}
		return writeResult(stdout, result.Volumes, opts.format, podVolumeRows)
	}

	result, err := client.Inventory(ctx, namespace, opts.categories...)
	if err != nil {
		return fmt.Errorf("inventory namespace %q: %w", namespace, err)
	}
	return writeResult(stdout, result.Claims, opts.format, claimRows)
}

// parseOptions validates flags and defaults the output format to JSON without
// loading cluster configuration. A help request returns flag.ErrHelp after
// writing the usage text, or the write error if that fails.
func parseOptions(args []string, help io.Writer) (options, error) {
	var opts options
	flags := flag.NewFlagSet("discovery", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// Reserve stdout for query results and explicitly requested help.
	flags.Usage = func() {}
	flags.StringVar(&opts.kubeconfig, "kubeconfig", "", "Path to a kubeconfig file (default uses standard kubeconfig loading)")
	flags.StringVar(&opts.context, "context", "", "Kubeconfig context (default uses the current context)")
	flags.StringVar(&opts.namespace, "namespace", "", "Namespace (default uses the kubeconfig context)")
	flags.Func("pod", "Name of the `pod` to resolve from the cluster", func(name string) error {
		if name == "" {
			return errors.New("pod name must not be empty")
		}
		opts.podName = name
		return nil
	})
	flags.StringVar(&opts.format, "format", "json", "Output format (json, yaml, or list)")
	flags.StringVar(&opts.format, "output", "json", "Alias for --format")
	flags.Func("category", "doguv2, doguv3, or component (repeat to combine, default selects all)", func(value string) error {
		category := discovery.Category(value)
		switch category {
		case discovery.DoguV2, discovery.DoguV3, discovery.Component:
			opts.categories = append(opts.categories, category)
			return nil
		default:
			return fmt.Errorf("unknown category %q", value)
		}
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			const intro = "Usage: discovery [options]\n" +
				"Print migration PVCs or the selected volumes of a Pod.\n" +
				"This command only reads Kubernetes resources.\n"
			// PrintDefaults cannot report write errors, so render to memory first.
			var defaults strings.Builder
			flags.SetOutput(&defaults)
			flags.PrintDefaults()
			if _, writeErr := io.WriteString(help, intro+defaults.String()); writeErr != nil {
				return options{}, fmt.Errorf("write discovery help: %w", writeErr)
			}
		}
		return options{}, err
	}
	if flags.NArg() != 0 {
		return options{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	switch opts.format {
	case "json", "yaml", "list":
		return opts, nil
	default:
		return options{}, fmt.Errorf("unsupported output format %q: expected json, yaml, or list", opts.format)
	}
}

// clusterDiscovery resolves the kubeconfig context, constructs the cluster
// clients, and supplies the kubeconfig namespace if none was specified.
func clusterDiscovery(opts options) (discovery.Discovery, coreclient.CoreV1Interface, string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = opts.kubeconfig
	config := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: opts.context})
	restConfig, err := config.ClientConfig()
	if err != nil {
		return nil, nil, "", fmt.Errorf("load Kubernetes client configuration: %w", err)
	}
	namespace := opts.namespace
	if namespace == "" {
		namespace, _, err = config.Namespace()
		if err != nil {
			return nil, nil, "", fmt.Errorf("resolve Kubernetes namespace: %w", err)
		}
	}
	kube, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, nil, "", fmt.Errorf("create Kubernetes client: %w", err)
	}
	scheme := runtime.NewScheme()
	schemeBuilder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme)
	if err := schemeBuilder.AddToScheme(scheme); err != nil {
		return nil, nil, "", fmt.Errorf("register discovery resource types: %w", err)
	}
	resources, err := client.New(restConfig, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, "", fmt.Errorf("create discovery resource client: %w", err)
	}
	return discovery.New(kube, resources), kube.CoreV1(), namespace, nil
}

// writeResult writes items in the validated format and uses tableRows for list
// output. Nil items are treated as an empty slice. Encoding and write failures
// are returned to the caller.
func writeResult[T any](stdout io.Writer, items []T, format string, tableRows func([]T) [][]string) error {
	if items == nil {
		items = []T{}
	}
	switch format {
	case "list":
		if err := writeTable(stdout, tableRows(items)); err != nil {
			return fmt.Errorf("write discovery result: %w", err)
		}
	case "yaml":
		data, err := yaml.Marshal(items)
		if err != nil {
			return fmt.Errorf("format discovery result: %w", err)
		}
		if _, err := stdout.Write(data); err != nil {
			return fmt.Errorf("write discovery result: %w", err)
		}
	default:
		if err := json.NewEncoder(stdout).Encode(items); err != nil {
			return fmt.Errorf("write discovery result: %w", err)
		}
	}
	return nil
}
