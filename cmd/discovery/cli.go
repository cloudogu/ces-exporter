// Package discoverycli provides the local command-line interface for testing PVC discovery.
package discoverycli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/cloudogu/ces-exporter/discovery"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// options holds the Kubernetes target and the scope of one read-only query.
type options struct {
	kubeconfig string
	context    string
	namespace  string
	podFile    string
	output     string
	categories []discovery.Category
}

// Run executes one query through the public discovery library. It writes the
// claim or pod-volume array to stdout and any findings to stderr. A query
// failure returns an error before writing inventory output.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	opts, err := parseOptions(args, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	var pod *corev1.Pod
	if opts.podFile != "" {
		pod, err = readPod(opts.podFile)
		if err != nil {
			return err
		}
		if pod.Namespace != "" {
			// Preserve the namespace of an explicitly namespaced Pod. A flag
			// that disagrees would otherwise query the wrong controllers.
			if opts.namespace != "" && opts.namespace != pod.Namespace {
				return fmt.Errorf("pod namespace %q differs from --namespace %q", pod.Namespace, opts.namespace)
			}
			opts.namespace = pod.Namespace
		}
	}
	client, namespace, err := clusterDiscovery(opts)
	if err != nil {
		return err
	}
	if pod != nil {
		pod.Namespace = namespace
		result, err := client.ResolvePod(ctx, pod, opts.categories...)
		if err != nil {
			return fmt.Errorf("resolve pod %q in namespace %q: %w", pod.Name, namespace, err)
		}
		return writeResult(stdout, stderr, result.Volumes, result.Findings)
	}

	result, err := client.Inventory(ctx, namespace, opts.categories...)
	if err != nil {
		return fmt.Errorf("inventory namespace %q: %w", namespace, err)
	}
	return writeResult(stdout, stderr, result.Claims, result.Findings)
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
	flags.StringVar(&opts.namespace, "namespace", "", "Namespace (default uses the Pod namespace, then the kubeconfig context)")
	flags.StringVar(&opts.podFile, "pod-file", "", "Path to one v1 Pod manifest in YAML or JSON")
	flags.StringVar(&opts.output, "output", "json", "Output format (json)")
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
			fmt.Fprintln(help, "Print a JSON array of migration PVCs or the selected volumes from a local Pod manifest.")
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

// clusterDiscovery resolves the kubeconfig context, constructs both read
// clients, and supplies the kubeconfig namespace if none was specified.
func clusterDiscovery(opts options) (discovery.Discovery, string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = opts.kubeconfig
	config := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: opts.context})
	restConfig, err := config.ClientConfig()
	if err != nil {
		return nil, "", fmt.Errorf("load Kubernetes client configuration: %w", err)
	}
	namespace := opts.namespace
	if namespace == "" {
		namespace, _, err = config.Namespace()
		if err != nil {
			return nil, "", fmt.Errorf("resolve Kubernetes namespace: %w", err)
		}
	}
	kube, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, "", fmt.Errorf("create Kubernetes client: %w", err)
	}
	ces, err := dynamic.NewForConfig(restConfig)
	if err != nil {
		return nil, "", fmt.Errorf("create dynamic Kubernetes client: %w", err)
	}
	return discovery.New(kube, ces), namespace, nil
}

// readPod reads exactly one v1 Pod from a local YAML or JSON manifest.
func readPod(path string) (*corev1.Pod, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open pod manifest: %w", err)
	}
	defer file.Close()

	decoder := yaml.NewYAMLOrJSONDecoder(file, 4096)
	var pod corev1.Pod
	if err := decoder.Decode(&pod); err != nil {
		return nil, fmt.Errorf("read pod manifest %q: %w", path, err)
	}
	if pod.APIVersion != "v1" || pod.Kind != "Pod" {
		return nil, fmt.Errorf("pod manifest %q must contain a v1 Pod", path)
	}
	for {
		var extra json.RawMessage
		err := decoder.Decode(&extra)
		if errors.Is(err, io.EOF) {
			return &pod, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read pod manifest %q: %w", path, err)
		}
		// Trailing document separators and comments do not represent objects.
		data := bytes.TrimSpace(extra)
		if len(data) > 0 && !bytes.Equal(data, []byte("null")) {
			return nil, fmt.Errorf("pod manifest %q contains more than one object", path)
		}
	}
}

// writeResult emits findings and encodes a successful result as a JSON array.
func writeResult[T any](stdout, stderr io.Writer, items []T, findings []discovery.Finding) error {
	for _, finding := range findings {
		if _, err := fmt.Fprintf(stderr, "finding: %s\n", finding.Message); err != nil {
			return fmt.Errorf("write discovery finding: %w", err)
		}
	}
	if items == nil {
		items = []T{}
	}
	if err := json.NewEncoder(stdout).Encode(items); err != nil {
		return fmt.Errorf("write discovery result: %w", err)
	}
	return nil
}
