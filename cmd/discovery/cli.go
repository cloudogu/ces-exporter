// Package discoverycli provides the local command-line interface for testing PVC discovery.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/cloudogu/ces-exporter/discovery"
	componentclient "github.com/cloudogu/k8s-component-lib/client"
	doguclient "github.com/cloudogu/k8s-dogu-lib/v3/client"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

// options holds the Kubernetes target, scope, and output format of one read-only query.
type options struct {
	kubeconfig  string
	context     string
	namespace   string
	podName     string
	output      string
	prettyPrint bool
	categories  []discovery.Category
}

// Run executes one query through the public discovery library. It writes the
// claim or pod-volume list to stdout as JSON or YAML and any findings to
// stderr. A query failure returns an error before writing inventory output.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	opts, err := parseOptions(args, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	client, core, namespace, err := clusterDiscovery(opts)
	if err != nil {
		return err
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
		return writeResult(stdout, stderr, result.Volumes, result.Findings, opts.prettyPrint)
	}

	result, err := client.Inventory(ctx, namespace, opts.categories...)
	if err != nil {
		return fmt.Errorf("inventory namespace %q: %w", namespace, err)
	}
	return writeResult(stdout, stderr, result.Claims, result.Findings, opts.prettyPrint)
}

// parseOptions validates flags and prints help without loading cluster configuration.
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
	flags.StringVar(&opts.output, "output", "json", "Output format (json)")
	flags.BoolVar(&opts.prettyPrint, "prettyprint", false, "Print the result as a readable YAML list")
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
			fmt.Fprintln(help, "Usage: discovery [options]")
			fmt.Fprintln(help, "Print migration PVCs or the selected volumes of a Pod.")
			fmt.Fprintln(help, "Findings are written to stderr. This command only reads Kubernetes resources.")
			flags.SetOutput(help)
			flags.PrintDefaults()
		}
		return options{}, err
	}
	if flags.NArg() != 0 {
		return options{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if opts.output != "json" {
		return options{}, fmt.Errorf("unsupported output format %q", opts.output)
	}
	return opts, nil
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
	dogus, err := doguclient.NewForConfig(restConfig)
	if err != nil {
		return nil, nil, "", fmt.Errorf("create Dogu client: %w", err)
	}
	components, err := componentclient.NewForConfig(restConfig)
	if err != nil {
		return nil, nil, "", fmt.Errorf("create Component client: %w", err)
	}
	return discovery.New(kube, dogus, components), kube.CoreV1(), namespace, nil
}

// writeResult emits findings to stderr and writes a JSON array or a readable
// YAML list to stdout. It returns the first encoding or write error.
func writeResult[T any](stdout, stderr io.Writer, items []T, findings []discovery.Finding, prettyPrint bool) error {
	for _, finding := range findings {
		if _, err := fmt.Fprintf(stderr, "finding: %s\n", finding.Message); err != nil {
			return fmt.Errorf("write discovery finding: %w", err)
		}
	}
	if items == nil {
		items = []T{}
	}
	if prettyPrint {
		data, err := yaml.Marshal(items)
		if err != nil {
			return fmt.Errorf("format discovery result: %w", err)
		}
		if _, err := stdout.Write(data); err != nil {
			return fmt.Errorf("write discovery result: %w", err)
		}
		return nil
	}
	if err := json.NewEncoder(stdout).Encode(items); err != nil {
		return fmt.Errorf("write discovery result: %w", err)
	}
	return nil
}
