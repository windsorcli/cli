// The TalosClusterClient is a Talos-specific implementation of the ClusterClient interface.
// It provides cluster operations and health checks using the Talos API and gRPC.
// The TalosClusterClient acts as the primary interface for Talos cluster management.
// It coordinates node health checks, API operations, and connection lifecycle.

package cluster

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/client-go/tools/clientcmd"
)

// =============================================================================
// Types
// =============================================================================

// TalosClusterClient implements ClusterClient for Talos clusters
type TalosClusterClient struct {
	*BaseClusterClient
	shims  *Shims
	config *clientconfig.Config
	client *client.Client
}

// =============================================================================
// Constructor
// =============================================================================

// NewTalosClusterClient creates a new TalosClusterClient instance with default configuration
func NewTalosClusterClient() *TalosClusterClient {
	return &TalosClusterClient{
		BaseClusterClient: NewBaseClusterClient(),
		shims:             NewShims(),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// WaitForNodesHealthy waits for nodes to be healthy and optionally match a specific version.
// It polls each node continuously, checking service health and version status until all nodes
// meet the criteria or timeout occurs. For each node, it validates that all critical services
// are running and healthy, and if expectedVersion is provided, verifies the node is running
// that specific version. Services listed in skipServices are ignored during health checks.
// Each node is reached through the talosconfig endpoints, so a node address need not be dialable.
// The method provides detailed status output for each node during polling, showing healthy/unhealthy
// services and version information. Returns an error with specific details about which nodes
// failed health checks or version validation if timeout is reached.
func (c *TalosClusterClient) WaitForNodesHealthy(ctx context.Context, nodeAddresses []string, expectedVersion string, skipServices []string) error {
	if err := c.ensureClient(); err != nil {
		return werror.Wrap(err, "failed to initialize Talos client")
	}

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(c.healthCheckTimeout)
	}

	var unhealthyNodes []string
	var versionMismatchNodes []string

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("timeout waiting for nodes to be ready")
		default:
			allReady := true
			unhealthyNodes = nil
			versionMismatchNodes = nil

			for _, nodeAddress := range nodeAddresses {
				healthy, healthyServices, unhealthyServices, err := c.getNodeHealthDetails(ctx, nodeAddress, skipServices)
				if err != nil {
					fmt.Printf("Node %s: ERROR - %v\n", nodeAddress, err)
					allReady = false
					continue
				}

				var versionStatus string
				var versionOK bool = true
				if expectedVersion != "" {
					version, err := c.getNodeVersion(ctx, nodeAddress)
					if err != nil {
						versionStatus = fmt.Sprintf("version error: %v", err)
						versionOK = false
					} else if version != expectedVersion {
						versionStatus = fmt.Sprintf("version %s (expected %s)", version, expectedVersion)
						versionOK = false
						versionMismatchNodes = append(versionMismatchNodes, nodeAddress)
					} else {
						versionStatus = fmt.Sprintf("version %s", version)
					}
				}

				var statusParts []string

				if healthy {
					statusParts = append(statusParts, "HEALTHY")
				} else {
					statusParts = append(statusParts, "UNHEALTHY")
					unhealthyNodes = append(unhealthyNodes, nodeAddress)
					allReady = false
				}

				if len(healthyServices) > 0 {
					statusParts = append(statusParts, fmt.Sprintf("healthy services: %s", strings.Join(healthyServices, ", ")))
				}

				if len(unhealthyServices) > 0 {
					statusParts = append(statusParts, fmt.Sprintf("unhealthy services: %s", strings.Join(unhealthyServices, ", ")))
				}

				if versionStatus != "" {
					statusParts = append(statusParts, versionStatus)
				}

				fmt.Printf("Node %s: %s\n", nodeAddress, strings.Join(statusParts, " | "))

				if !healthy || !versionOK {
					allReady = false
				}
			}

			if allReady {
				return nil
			}

			time.Sleep(c.healthCheckPollInterval)
		}
	}

	var errorParts []string

	if len(unhealthyNodes) > 0 {
		errorParts = append(errorParts, fmt.Sprintf("unhealthy nodes: %s", strings.Join(unhealthyNodes, ", ")))
	}

	if len(versionMismatchNodes) > 0 {
		errorParts = append(errorParts, fmt.Sprintf("version mismatch nodes: %s", strings.Join(versionMismatchNodes, ", ")))
	}

	if len(errorParts) > 0 {
		return fmt.Errorf("timeout waiting for nodes (%s)", strings.Join(errorParts, "; "))
	}

	return fmt.Errorf("timeout waiting for nodes to be ready")
}

// UpgradeNodes upgrades the specified nodes to the specified image.
// It iterates through each node address and initiates an upgrade using the Talos Upgrade API.
// powercycle requests a full ACPI reboot instead of the default kexec, needed on platforms
// (e.g. nested virtualization) where kexec doesn't reliably register as an offline transition.
// Returns an error if any node upgrade fails or if the Talos client cannot be initialized.
func (c *TalosClusterClient) UpgradeNodes(ctx context.Context, nodeAddresses []string, image string, powercycle bool) error {
	if err := c.ensureClient(); err != nil {
		return werror.Wrap(err, "failed to initialize Talos client")
	}

	for _, nodeAddress := range nodeAddresses {
		fmt.Printf("upgrading node %s\n", nodeAddress)

		nodeCtx := c.shims.TalosWithNodes(ctx, nodeAddress)
		err := c.shims.TalosUpgrade(nodeCtx, c.client, image, powercycle)

		if err != nil {
			return werror.Wrap(err, "failed to upgrade node %s", nodeAddress)
		}
	}

	return nil
}

// bootIDPath is the standard Linux kernel pseudo-file exposing a unique ID
// generated fresh on every boot, used to confirm a genuine reboot occurred.
const bootIDPath = "/proc/sys/kernel/random/boot_id"

// CaptureNodeBootIDs reads each node's current kernel boot ID through the talosconfig
// endpoints. A node whose boot ID can't be read (permission denied, unreachable) is
// omitted from the result rather than failing the capture outright. If the client
// itself can't be initialized (e.g. TALOSCONFIG unset), every node is omitted.
func (c *TalosClusterClient) CaptureNodeBootIDs(ctx context.Context, nodeAddresses []string) map[string]string {
	bootIDs := make(map[string]string, len(nodeAddresses))

	if err := c.ensureClient(); err != nil {
		return bootIDs
	}

	for _, nodeAddress := range nodeAddresses {
		bootID, err := c.getNodeBootID(ctx, nodeAddress)
		if err != nil {
			continue
		}

		bootIDs[nodeAddress] = bootID
	}

	return bootIDs
}

// getNodeBootID reads the kernel boot ID of one node. It connects through the talosconfig
// endpoints and sends the request to the node as a single target, as `talosctl -n` does.
// A new connection on each call keeps a reboot of an endpoint node from leaving a stale one.
func (c *TalosClusterClient) getNodeBootID(ctx context.Context, nodeAddress string) (string, error) {
	nodeClient, err := c.shims.TalosNewClient(ctx, client.WithConfig(c.config))
	if err != nil {
		return "", err
	}
	defer c.shims.TalosClose(nodeClient)

	reader, err := c.shims.TalosRead(c.shims.TalosWithNode(ctx, nodeAddress), nodeClient, bootIDPath)
	if err != nil {
		return "", err
	}
	defer reader.Close() //nolint:errcheck

	body, err := io.ReadAll(reader)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(body)), nil
}

// WaitForNodesReboot waits for nodes to reboot then come back online healthy. Phase 1
// polls each node's kernel boot ID until it differs from preActionBootIDs, confirming a
// genuine reboot occurred; unlike watching for the node to become unreachable, this
// can't miss a reboot that completes between polls, and isn't fooled by transient
// connectivity blips that were never a real reboot. A node missing from
// preActionBootIDs (its boot ID couldn't be captured beforehand) is treated as already
// satisfied. offlineTimeout caps phase 1; zero uses the context deadline. Phase 2
// re-initializes the client and delegates to WaitForNodesHealthy to wait for all nodes
// to return to a healthy state within the remaining context deadline. Returns an error
// if either phase times out or if the client cannot be initialized.
func (c *TalosClusterClient) WaitForNodesReboot(ctx context.Context, nodeAddresses []string, preActionBootIDs map[string]string, expectedVersion string, skipServices []string, offlineTimeout time.Duration) error {
	if err := c.ensureClient(); err != nil {
		return werror.Wrap(err, "failed to initialize Talos client")
	}

	overallDeadline, ok := ctx.Deadline()
	if !ok {
		overallDeadline = time.Now().Add(c.healthCheckTimeout)
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, overallDeadline)
		defer cancel()
	}

	// Phase 1: poll each node's boot ID until it differs from before the upgrade.
	// Use offlineTimeout as a sub-deadline so we don't burn the full timeout waiting.
	rebootDeadline := overallDeadline
	if offlineTimeout > 0 {
		candidate := time.Now().Add(offlineTimeout)
		if candidate.Before(rebootDeadline) {
			rebootDeadline = candidate
		}
	}

	fmt.Printf("Waiting for nodes to reboot...\n")
	rebootConfirmed := false
	for !rebootConfirmed && time.Now().Before(rebootDeadline) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("timeout waiting for nodes to reboot")
		default:
		}

		allRebooted := true
		for _, nodeAddress := range nodeAddresses {
			preBootID, tracked := preActionBootIDs[nodeAddress]
			if !tracked {
				continue
			}

			currentBootID, err := c.getNodeBootID(ctx, nodeAddress)
			if err != nil || currentBootID == preBootID {
				fmt.Printf("Node %s: waiting for reboot\n", nodeAddress)
				allRebooted = false
				continue
			}

			fmt.Printf("Node %s: rebooted\n", nodeAddress)
		}

		if allRebooted {
			rebootConfirmed = true
		} else {
			time.Sleep(c.healthCheckPollInterval)
		}
	}

	if !rebootConfirmed {
		return fmt.Errorf("timeout waiting for nodes to reboot")
	}

	fmt.Printf("All nodes rebooted, waiting for reboot to complete...\n")

	// Phase 2: reset client and wait for nodes to come back healthy.
	c.Close()
	c.client = nil
	return c.WaitForNodesHealthy(ctx, nodeAddresses, expectedVersion, skipServices)
}

// IsControlPlaneNode reports whether a node is a control-plane node. It initializes the
// Talos client, then checks the node role with isControlPlaneNode. It returns an error when
// the client cannot be initialized or the role cannot be read.
func (c *TalosClusterClient) IsControlPlaneNode(ctx context.Context, nodeAddress string) (bool, error) {
	if err := c.ensureClient(); err != nil {
		return false, werror.Wrap(err, "failed to initialize Talos client")
	}
	return c.isControlPlaneNode(ctx, nodeAddress)
}

// WaitForControlPlaneAPIReady waits until the kube-apiserver on a control-plane node answers
// GET /readyz with 200. It reads the node role first and retries connection errors while the node
// reboots. A node without the etcd service is a worker, and the method returns nil. The poll uses
// the admin kubeconfig from Talos and verifies the apiserver certificate against the cluster CA.
// The deadline is the context deadline, or DefaultAPIServerReadyTimeout when the context has none.
// outputFunc, when not nil, receives a message on each failed poll.
func (c *TalosClusterClient) WaitForControlPlaneAPIReady(ctx context.Context, nodeAddress string, outputFunc func(string)) error {
	if err := c.ensureClient(); err != nil {
		return werror.Wrap(err, "failed to initialize Talos client")
	}

	deadline := pollDeadline(ctx, constants.DefaultAPIServerReadyTimeout)

	isControlPlane, err := c.waitForNodeRole(ctx, nodeAddress, deadline)
	if err != nil {
		return werror.Wrap(err, "failed to determine node role for %s", nodeAddress)
	}
	if !isControlPlane {
		return nil
	}

	requestTimeout := c.healthCheckPollInterval / 2
	if requestTimeout <= 0 {
		requestTimeout = 5 * time.Second
	}

	address := net.JoinHostPort(nodeAddress, fmt.Sprintf("%d", constants.DefaultAPIServerPort))
	readyzURL := "https://" + address + "/readyz"

	var httpClient *http.Client
	defer func() {
		if httpClient != nil {
			httpClient.CloseIdleConnections()
		}
	}()
	probe := func(ctx context.Context) error {
		if httpClient == nil {
			client, err := c.apiServerHTTPClient(ctx, nodeAddress, requestTimeout)
			if err != nil {
				return err
			}
			httpClient = client
		}
		return c.probeReadyz(ctx, httpClient, readyzURL)
	}
	onFail := func(error) {
		if outputFunc != nil {
			outputFunc(fmt.Sprintf("kube-apiserver on %s not ready, retrying...", address))
		}
	}
	if err := pollUntil(ctx, deadline, c.healthCheckPollInterval, probe, onFail); err != nil {
		return werror.Wrap(err, "timeout waiting for kube-apiserver on %s", address)
	}
	return nil
}

// CheckEtcdHealth checks the etcd cluster once through the given control-plane node. It lists the
// members and fails on a learner or a member that has not started. It reads the status of each
// member through its client URL host and fails on a status error or a member with no leader. It
// fails on any active etcd alarm. When expectedMembers is more than 0, it fails if the member count
// differs. It returns the member count.
func (c *TalosClusterClient) CheckEtcdHealth(ctx context.Context, nodeAddress string, expectedMembers int) (int, error) {
	if err := c.ensureClient(); err != nil {
		return 0, werror.Wrap(err, "failed to initialize Talos client")
	}

	nodeClient, err := c.shims.TalosNewClient(ctx, client.WithConfig(c.config))
	if err != nil {
		return 0, werror.Wrap(err, "failed to create Talos client")
	}
	defer c.shims.TalosClose(nodeClient)

	listResp, err := c.shims.TalosEtcdMemberList(c.shims.TalosWithNode(ctx, nodeAddress), nodeClient, &machine.EtcdMemberListRequest{QueryLocal: false})
	if err != nil {
		return 0, werror.Wrap(err, "failed to list etcd members through %s", nodeAddress)
	}
	var members []*machine.EtcdMember
	for _, msg := range listResp.GetMessages() {
		members = append(members, msg.GetMembers()...)
	}
	if len(members) == 0 {
		return 0, fmt.Errorf("etcd on %s reported no members", nodeAddress)
	}

	for _, member := range members {
		if err := c.checkEtcdMember(ctx, nodeClient, member); err != nil {
			return 0, err
		}
	}

	alarmResp, err := c.shims.TalosEtcdAlarmList(c.shims.TalosWithNode(ctx, nodeAddress), nodeClient)
	if err != nil {
		return 0, werror.Wrap(err, "failed to list etcd alarms through %s", nodeAddress)
	}
	for _, msg := range alarmResp.GetMessages() {
		for _, alarm := range msg.GetMemberAlarms() {
			if alarm.GetAlarm() != machine.EtcdMemberAlarm_NONE {
				return 0, fmt.Errorf("etcd member %x has an active %s alarm", alarm.GetMemberId(), alarm.GetAlarm())
			}
		}
	}

	if expectedMembers > 0 && len(members) != expectedMembers {
		return 0, fmt.Errorf("etcd has %d members, expected %d", len(members), expectedMembers)
	}
	return len(members), nil
}

// WaitForEtcdHealthy polls CheckEtcdHealth through the given control-plane node until it passes.
// The deadline is the context deadline, or DefaultEtcdHealthyTimeout when the context has none.
// outputFunc, when not nil, receives a message on each failed poll. It returns the last check error
// on timeout.
func (c *TalosClusterClient) WaitForEtcdHealthy(ctx context.Context, nodeAddress string, expectedMembers int, outputFunc func(string)) error {
	deadline := pollDeadline(ctx, constants.DefaultEtcdHealthyTimeout)
	probe := func(ctx context.Context) error {
		_, err := c.CheckEtcdHealth(ctx, nodeAddress, expectedMembers)
		return err
	}
	onFail := func(err error) {
		if outputFunc != nil {
			outputFunc(fmt.Sprintf("etcd is not healthy through %s, retrying: %v", nodeAddress, err))
		}
	}
	if err := pollUntil(ctx, deadline, c.healthCheckPollInterval, probe, onFail); err != nil {
		return werror.Wrap(err, "timeout waiting for etcd to become healthy through %s", nodeAddress)
	}
	return nil
}

// GetNodeVersion returns the Talos version of one node, without the leading "v".
// It loads the talosconfig first, so it works as the first call on a new client. It returns an
// error when the talosconfig cannot be loaded, the node cannot be reached, or it reports no version.
func (c *TalosClusterClient) GetNodeVersion(ctx context.Context, nodeAddress string) (string, error) {
	if err := c.ensureClient(); err != nil {
		return "", werror.Wrap(err, "failed to initialize Talos client")
	}
	return c.getNodeVersion(ctx, nodeAddress)
}

// Close releases resources held by the TalosClusterClient.
// It safely closes the underlying Talos gRPC client connection if one exists and sets
// the client reference to nil to prevent further use. This method is safe to call
// multiple times and handles the case where no client connection was established.
func (c *TalosClusterClient) Close() {
	if c.client != nil {
		c.shims.TalosClose(c.client)
		c.client = nil
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// ensureClient creates the Talos client when it is not set.
// It loads the Talos configuration from the path in TALOSCONFIG, then creates the gRPC client.
// It returns an error if the configuration does not load or the client creation fails.
// A TALOSCONFIG that is not set returns an error with a remediation hint.
func (c *TalosClusterClient) ensureClient() error {
	if c.client != nil {
		return nil
	}

	configPath := c.shims.Getenv("TALOSCONFIG")
	if configPath == "" {
		return werror.New("TALOSCONFIG environment variable not set", "Set TALOSCONFIG to the path of the Talos configuration file.", nil)
	}

	var err error
	c.config, err = c.shims.TalosConfigOpen(configPath)
	if err != nil {
		return werror.Wrap(err, "error loading Talos config")
	}

	c.client, err = c.shims.TalosNewClient(context.Background(),
		client.WithConfig(c.config),
	)
	if err != nil {
		return werror.Wrap(err, "error creating Talos client")
	}

	return nil
}

// getNodeHealthDetails gets detailed health information for a single node.
// It creates a node-specific context targeting the given node address, then queries
// the Talos ServiceList API to retrieve all services running on that node. For each
// service, it checks both the running state and health status to determine if the
// service is fully operational. Services listed in skipServices are excluded from
// health checks entirely. Only essential services (apid, machined, kubelet, etcd, trustd)
// determine overall node health — non-essential services are reported but do not affect
// the healthy result. Extension services that explicitly report Unknown=true (e.g. ext-iscsid)
// are treated as healthy when running. A nil health field is distinct from Unknown=true
// and is treated as unhealthy. Returns the overall node health status, lists of healthy
// and unhealthy service names, and any error encountered during the API call.
func (c *TalosClusterClient) getNodeHealthDetails(ctx context.Context, nodeAddress string, skipServices []string) (bool, []string, []string, error) {
	nodeCtx := c.shims.TalosWithNodes(ctx, nodeAddress)

	serviceResp, err := c.shims.TalosServiceList(nodeCtx, c.client)
	if err != nil {
		return false, nil, nil, err
	}

	skipMap := make(map[string]bool)
	for _, svc := range skipServices {
		skipMap[svc] = true
	}

	// Essential services that must be healthy for the node to be considered healthy.
	// Based on Talos machine status controller requirements.
	essentialServices := map[string]bool{
		"apid":     true,
		"machined": true,
		"kubelet":  true,
		"etcd":     true,
		"trustd":   true,
	}

	var healthyServices []string
	var unhealthyServices []string
	overallHealthy := true

	for _, serviceList := range serviceResp.GetMessages() {
		for _, service := range serviceList.GetServices() {
			serviceName := service.GetId()

			if skipMap[serviceName] {
				continue
			}

			state := service.GetState()
			health := service.GetHealth()

			isRunning := state == "Running"
			healthUnknown := health != nil && health.GetUnknown()
			isHealthy := isRunning && ((health != nil && health.GetHealthy()) || healthUnknown)

			if isHealthy {
				healthyServices = append(healthyServices, serviceName)
			} else {
				unhealthyServices = append(unhealthyServices, serviceName)
				if essentialServices[serviceName] {
					overallHealthy = false
				}
			}
		}
	}

	return overallHealthy, healthyServices, unhealthyServices, nil
}

// apiServerHTTPClient builds an HTTP client for the kube-apiserver on a control-plane node. It reads
// the admin kubeconfig through Talos and trusts only the cluster CA. It presents the kubeconfig
// client certificate and verifies the server name "kubernetes", which every apiserver certificate has.
func (c *TalosClusterClient) apiServerHTTPClient(ctx context.Context, nodeAddress string, timeout time.Duration) (*http.Client, error) {
	raw, err := c.shims.TalosKubeconfig(c.shims.TalosWithNode(ctx, nodeAddress), c.client)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read kubeconfig through %s", nodeAddress)
	}
	tlsConfig, err := apiServerTLSConfig(raw)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{TLSClientConfig: tlsConfig},
	}, nil
}

// probeReadyz sends one GET request to readyzURL. It returns nil only for a 200 response.
func (c *TalosClusterClient) probeReadyz(ctx context.Context, httpClient *http.Client, readyzURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, readyzURL, nil)
	if err != nil {
		return err
	}
	resp, err := c.shims.HTTPDo(httpClient, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("readyz returned status %d", resp.StatusCode)
	}
	return nil
}

// checkEtcdMember fails when an etcd member is a learner or has not started. Otherwise it reads the
// member status through the host of its first client URL and fails on a status error or no leader.
func (c *TalosClusterClient) checkEtcdMember(ctx context.Context, nodeClient *client.Client, member *machine.EtcdMember) error {
	if member.GetIsLearner() {
		return fmt.Errorf("etcd member %s is a learner", member.GetHostname())
	}
	if member.GetHostname() == "" || len(member.GetClientUrls()) == 0 {
		return fmt.Errorf("etcd member %x has not started", member.GetId())
	}

	clientURL, err := url.Parse(member.GetClientUrls()[0])
	if err != nil || clientURL.Hostname() == "" {
		return fmt.Errorf("etcd member %s has an invalid client URL %q", member.GetHostname(), member.GetClientUrls()[0])
	}
	host := clientURL.Hostname()

	statusResp, err := c.shims.TalosEtcdStatus(c.shims.TalosWithNode(ctx, host), nodeClient)
	if err != nil {
		return werror.Wrap(err, "failed to read etcd status of member %s", member.GetHostname())
	}
	messages := statusResp.GetMessages()
	if len(messages) == 0 || messages[0].GetMemberStatus() == nil {
		return fmt.Errorf("etcd member %s returned no status", member.GetHostname())
	}
	memberStatus := messages[0].GetMemberStatus()
	if len(memberStatus.GetErrors()) > 0 {
		return fmt.Errorf("etcd member %s reports errors: %s", member.GetHostname(), strings.Join(memberStatus.GetErrors(), "; "))
	}
	if memberStatus.GetLeader() == 0 {
		return fmt.Errorf("etcd member %s has no leader", member.GetHostname())
	}
	return nil
}

// isControlPlaneNode determines whether a node is a control-plane node by checking
// whether the Talos ServiceList reports an etcd service. etcd runs only on control-plane
// nodes, so its presence is a reliable role signal. Returns an error only if the
// ServiceList API call fails.
func (c *TalosClusterClient) isControlPlaneNode(ctx context.Context, nodeAddress string) (bool, error) {
	nodeCtx := c.shims.TalosWithNodes(ctx, nodeAddress)
	serviceResp, err := c.shims.TalosServiceList(nodeCtx, c.client)
	if err != nil {
		return false, err
	}
	for _, serviceList := range serviceResp.GetMessages() {
		for _, service := range serviceList.GetServices() {
			if service.GetId() == "etcd" {
				return true, nil
			}
		}
	}
	return false, nil
}

// waitForNodeRole reads the node role with isControlPlaneNode and retries connection
// errors every health check poll interval until the deadline. Other errors return at once.
// After the deadline it returns the last connection error.
func (c *TalosClusterClient) waitForNodeRole(ctx context.Context, nodeAddress string, deadline time.Time) (bool, error) {
	for {
		isControlPlane, err := c.isControlPlaneNode(ctx, nodeAddress)
		if err == nil {
			return isControlPlane, nil
		}
		if !isConnectionError(err) || !time.Now().Add(c.healthCheckPollInterval).Before(deadline) {
			return false, err
		}
		select {
		case <-ctx.Done():
			return false, err
		case <-time.After(c.healthCheckPollInterval):
		}
	}
}

// isConnectionError reports whether err comes from a node that is not reachable yet:
// connection refused, connection reset, timeout, or a gRPC Unavailable status.
func isConnectionError(err error) bool {
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	if status.Code(err) == codes.Unavailable {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{"connection refused", "connection reset", "i/o timeout"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// getNodeVersion gets the Talos version of one node. It connects through the talosconfig
// endpoints and sends the request to the node as a single target, as `talosctl -n` does.
// The endpoint returns an error for a node it cannot reach. Returns an error if the API call
// fails or the response has no version.
func (c *TalosClusterClient) getNodeVersion(ctx context.Context, nodeAddress string) (string, error) {
	nodeClient, err := c.shims.TalosNewClient(ctx, client.WithConfig(c.config))
	if err != nil {
		return "", err
	}
	defer c.shims.TalosClose(nodeClient)

	version, err := c.shims.TalosVersion(c.shims.TalosWithNode(ctx, nodeAddress), nodeClient)
	if err != nil {
		return "", err
	}
	if len(version.GetMessages()) == 0 || version.GetMessages()[0].GetVersion() == nil {
		return "", fmt.Errorf("node %s returned no version", nodeAddress)
	}

	versionTag := version.Messages[0].Version.Tag
	return strings.TrimPrefix(versionTag, "v"), nil
}

// =============================================================================
// Helpers
// =============================================================================

// pollDeadline returns the context deadline when the context has one. Otherwise it returns now plus
// limit.
func pollDeadline(ctx context.Context, limit time.Duration) time.Time {
	if deadline, ok := ctx.Deadline(); ok {
		return deadline
	}
	return time.Now().Add(limit)
}

// pollUntil calls probe until probe returns nil, the deadline passes, or ctx ends. Each probe gets a
// context that ends at the deadline. pollUntil waits interval between calls and gives each error to
// onFail when onFail is not nil. On failure it returns the last error from a probe that the context
// did not cancel. When no such error exists, it returns the context error.
func pollUntil(ctx context.Context, deadline time.Time, interval time.Duration, probe func(context.Context) error, onFail func(error)) error {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	var lastErr error
	for ctx.Err() == nil {
		err := probe(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
		lastErr = err
		if onFail != nil {
			onFail(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(interval):
		}
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	return lastErr
}

// apiServerTLSConfig builds a TLS configuration from the current context of a kubeconfig. It trusts
// only the cluster CA, presents the client certificate, and verifies the server name "kubernetes".
// It returns an error when the kubeconfig has no current context or no embedded CA or certificate.
func apiServerTLSConfig(raw []byte) (*tls.Config, error) {
	kubeconfig, err := clientcmd.Load(raw)
	if err != nil {
		return nil, werror.Wrap(err, "failed to parse kubeconfig")
	}
	kubeContext, ok := kubeconfig.Contexts[kubeconfig.CurrentContext]
	if !ok {
		return nil, fmt.Errorf("kubeconfig has no current context")
	}
	cluster, ok := kubeconfig.Clusters[kubeContext.Cluster]
	if !ok || len(cluster.CertificateAuthorityData) == 0 {
		return nil, fmt.Errorf("kubeconfig has no cluster CA for context %s", kubeconfig.CurrentContext)
	}
	authInfo, ok := kubeconfig.AuthInfos[kubeContext.AuthInfo]
	if !ok || len(authInfo.ClientCertificateData) == 0 || len(authInfo.ClientKeyData) == 0 {
		return nil, fmt.Errorf("kubeconfig has no client certificate for context %s", kubeconfig.CurrentContext)
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(cluster.CertificateAuthorityData) {
		return nil, fmt.Errorf("kubeconfig cluster CA is not valid PEM")
	}
	clientCert, err := tls.X509KeyPair(authInfo.ClientCertificateData, authInfo.ClientKeyData)
	if err != nil {
		return nil, werror.Wrap(err, "failed to load kubeconfig client certificate")
	}

	return &tls.Config{
		RootCAs:      roots,
		Certificates: []tls.Certificate{clientCert},
		ServerName:   "kubernetes",
		MinVersion:   tls.VersionTLS12,
	}, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure TalosClusterClient implements ClusterClient
var _ ClusterClient = (*TalosClusterClient)(nil)
