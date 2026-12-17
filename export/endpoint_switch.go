package export

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"strings"
	"time"

	"github.com/cloudogu/ces-exporter/internal/exportendpoint"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ErrEndpointNotReady marks an export endpoint whose sidecar did not answer
// behind the exporter Service within the timeout.
var ErrEndpointNotReady = errors.New("export endpoint is not ready")

// fieldOwner manages the selector of the exporter Service (server-side apply).
const fieldOwner = "ces-exporter"

// The banner is checked with growing intervals: a switch usually takes effect
// well within a second, so the first checks come early.
const (
	// firstCheckDelay gives the gateway a moment to follow the new selector;
	// checking at once would almost always reach the previous sidecar.
	firstCheckDelay = 100 * time.Millisecond
	// checkIntervalFactor multiplies the interval after each failed check.
	checkIntervalFactor = 2
)

const (
	// maxCheckInterval caps the growing interval between two banner checks.
	maxCheckInterval = 1 * time.Second
	// endpointTimeout limits the whole wait for the endpoint to answer.
	endpointTimeout = 10 * time.Second
)

// sshBannerPrefix starts the identification string of every SSH server (RFC 4253).
const sshBannerPrefix = "SSH-"

// EndpointSwitch points the exporter Service at the source Pod of one export
// endpoint and verifies through the SSH banner that its sidecar answers.
type EndpointSwitch struct {
	namespace  string
	resources  client.Client
	readBanner func(address string) (string, error)
	// firstCheck is the delay before the first banner check.
	firstCheck time.Duration
	// maxInterval caps the growing interval between two checks.
	maxInterval time.Duration
	// timeout limits the whole wait for the endpoint to answer.
	timeout time.Duration
}

// EndpointSwitchOption changes how an EndpointSwitch checks the endpoint.
type EndpointSwitchOption func(*EndpointSwitch)

// WithBannerReader replaces how the SSH banner is read from an address.
func WithBannerReader(readBanner func(address string) (string, error)) EndpointSwitchOption {
	return func(s *EndpointSwitch) { s.readBanner = readBanner }
}

// WithBackoff replaces when the banner is checked: first after firstCheck,
// then with doubling intervals up to maxInterval, until timeout.
func WithBackoff(firstCheck, maxInterval, timeout time.Duration) EndpointSwitchOption {
	return func(s *EndpointSwitch) { s.firstCheck, s.maxInterval, s.timeout = firstCheck, maxInterval, timeout }
}

// NewEndpointSwitch creates the switch for one namespace. By default it waits
// up to endpointTimeout, with checks at most maxCheckInterval apart.
func NewEndpointSwitch(namespace string, resources client.Client, opts ...EndpointSwitchOption) *EndpointSwitch {
	s := &EndpointSwitch{
		namespace:   namespace,
		resources:   resources,
		readBanner:  (&defaultSshBannerReader{}).readSSHBanner,
		firstCheck:  firstCheckDelay,
		maxInterval: maxCheckInterval,
		timeout:     endpointTimeout,
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// Select replaces the selector of the exporter Service with the label of
// endpointID. It returns the exporter port once the sidecar that answers
// through the in-cluster gateway announces exactly this endpoint ID in its SSH
// banner - the admission webhook makes each sidecar announce its endpoint ID.
// Concurrent calls are not locked against each other: the last one wins.
func (s *EndpointSwitch) Select(ctx context.Context, endpointID string) (int, error) {
	var service corev1.Service
	if err := s.resources.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: cesDoguExporter}, &service); err != nil {
		return 0, fmt.Errorf("get Service %q: %w", cesDoguExporter, err)
	}

	if len(service.Spec.Ports) == 0 {
		return 0, fmt.Errorf("service %q has no port", cesDoguExporter)
	}

	// Apply only the selector, without the read resourceVersion, so concurrent
	// switches do not conflict: the last one wins.
	selector := corev1ac.Service(cesDoguExporter, s.namespace).
		WithSpec(corev1ac.ServiceSpec().WithSelector(map[string]string{exportendpoint.LabelKey: endpointID}))
	if err := s.resources.Apply(ctx, selector, client.FieldOwner(fieldOwner), client.ForceOwnership); err != nil {
		return 0, fmt.Errorf("switch Service %q to endpoint %q: %w", cesDoguExporter, endpointID, err)
	}

	port := service.Spec.Ports[0].Port
	address := net.JoinHostPort(fmt.Sprintf("%s.%s.svc.cluster.local", cesLoadBalancer, s.namespace), fmt.Sprint(port))

	if err := s.waitForBanner(ctx, address, endpointID); err != nil {
		return 0, err
	}

	return int(port), nil
}

// waitForBanner checks the SSH banner at address with growing intervals until
// it announces endpointID. Right after the switch, the gateway may still route
// to the previous sidecar. If the endpoint does not answer within the timeout,
// the error names the result of the last check.
func (s *EndpointSwitch) waitForBanner(ctx context.Context, address, endpointID string) error {
	timeoutCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	// DelayFunc().Until keeps checking at maxInterval once the cap is reached.
	// Do not replace it with wait.ExponentialBackoffWithContext: there, reaching
	// Cap sets Steps to zero and ends the loop without a final check.
	intervals := wait.Backoff{Duration: s.firstCheck, Factor: checkIntervalFactor, Cap: s.maxInterval, Steps: math.MaxInt32}

	var checkErr error
	waitErr := intervals.DelayFunc().Until(timeoutCtx, false, true, func(context.Context) (bool, error) {
		checkErr = s.checkBanner(address, endpointID)
		if checkErr != nil {
			slog.Debug("export endpoint not ready, checking again", "endpoint", endpointID, "error", checkErr)
		}

		return checkErr == nil, nil
	})
	// Until fails only when timeoutCtx ends; the condition never returns an error.
	if waitErr == nil {
		return nil
	}

	// The client gave up; this is no statement about the endpoint.
	if ctx.Err() != nil {
		return fmt.Errorf("wait for endpoint %q: %w", endpointID, ctx.Err())
	}

	if checkErr == nil {
		checkErr = waitErr
	}

	return fmt.Errorf("%w: endpoint %q within %s: %w", ErrEndpointNotReady, endpointID, s.timeout, checkErr)
}

// checkBanner reads the SSH banner at address and verifies that its last word,
// the sshd VersionAddendum, is exactly endpointID.
func (s *EndpointSwitch) checkBanner(address, endpointID string) error {
	banner, err := s.readBanner(address)
	if err != nil {
		return fmt.Errorf("read SSH banner: %w", err)
	}

	words := strings.Fields(banner)
	if !strings.HasPrefix(banner, sshBannerPrefix) || len(words) < 2 {
		return fmt.Errorf("no endpoint ID in SSH banner %q", strings.TrimSpace(banner))
	}

	if announced := words[len(words)-1]; announced != endpointID {
		return fmt.Errorf("sidecar answered as %q", announced)
	}

	return nil
}
