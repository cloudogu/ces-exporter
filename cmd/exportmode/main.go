// Command exportmode manages the admission webhook's mode and restarts its Pods.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/cloudogu/ces-exporter/internal/exportwebhook"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("exportmode", flag.ContinueOnError)
	flags.SetOutput(stderr)
	kubeconfig := flags.String("kubeconfig", "", "Path to a kubeconfig file")
	kubeContext := flags.String("context", "", "Kubeconfig context (default is the current context)")
	namespace := flags.String("namespace", "", "Namespace (default comes from the context)")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: exportmode [options] <true|false|none|restart>")
		_, _ = fmt.Fprintln(stderr, "Set or delete the webhook's export mode using kubectl, or delete the Pods selected by discovery with restart.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	command := flags.Arg(0)
	if flags.NArg() != 1 {
		return fmt.Errorf("expected one command: true, false, none, or restart (see --help)")
	}
	switch command {
	case "restart":
		return restart(ctx, *kubeconfig, *kubeContext, *namespace, stdout)
	case "true", "false", "none":
	default:
		return fmt.Errorf("unknown command %q (see --help)", command)
	}

	var kubectlArgs []string
	if *kubeconfig != "" {
		kubectlArgs = append(kubectlArgs, "--kubeconfig", *kubeconfig)
	}
	if *kubeContext != "" {
		kubectlArgs = append(kubectlArgs, "--context", *kubeContext)
	}
	if *namespace != "" {
		kubectlArgs = append(kubectlArgs, "--namespace", *namespace)
	}

	var manifest io.Reader
	if command == "none" {
		kubectlArgs = append(kubectlArgs, "delete", "configmap", exportwebhook.ModeConfigMapName, "--ignore-not-found=true")
	} else {
		kubectlArgs = append(kubectlArgs, "apply", "-f", "-")
		manifest = strings.NewReader(fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: %s
data:
  %s: %q
`, exportwebhook.ModeConfigMapName, exportwebhook.ExportModeDataKey, command))
	}
	cmd := exec.CommandContext(ctx, "kubectl", kubectlArgs...)
	cmd.Stdin = manifest
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("update export mode using kubectl: %w", err)
	}
	return nil
}
