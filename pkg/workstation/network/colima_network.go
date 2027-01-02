// Guest networking for the Colima VM. Adds the iptables rule, over colima ssh, that lets host traffic reach
// the Docker bridge or Incus network inside the VM.

package network

import (
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/workstation/virt"
)

// =============================================================================
// Types
// =============================================================================

// ColimaNetworkManager is a BaseNetworkManager that also sets up forwarding inside the Colima VM.
type ColimaNetworkManager struct {
	BaseNetworkManager
	networkInterfaceProvider NetworkInterfaceProvider
}

// =============================================================================
// Constructor
// =============================================================================

// NewColimaNetworkManager returns a ColimaNetworkManager for rt. It panics if rt or
// networkInterfaceProvider is nil.
func NewColimaNetworkManager(rt *runtime.Runtime, networkInterfaceProvider NetworkInterfaceProvider) *ColimaNetworkManager {
	if rt == nil {
		panic("runtime is required")
	}
	if networkInterfaceProvider == nil {
		panic("network interface provider is required")
	}

	manager := &ColimaNetworkManager{
		BaseNetworkManager:       *NewBaseNetworkManager(rt),
		networkInterfaceProvider: networkInterfaceProvider,
	}

	return manager
}

// ConfigureGuest lets the host reach the Docker bridge inside the Colima VM, or the Incus network on
// platform incus. It does nothing if workstation.address is unset.
func (n *ColimaNetworkManager) ConfigureGuest() error {
	if n.configHandler.GetString("workstation.address") == "" {
		return nil
	}

	platform := n.configHandler.GetString("platform")
	networkCIDR := n.configHandler.GetString("network.cidr_block", constants.DefaultNetworkCIDR)
	if platform == "incus" {
		if err := n.configureIncusNetwork(networkCIDR); err != nil {
			return werror.Wrap(err, "error configuring incus network")
		}
		return n.setupForwardingRule(networkCIDR, virt.IncusNetworkName)
	}
	return n.configureDockerForwarding(networkCIDR)
}

// GuestNetworkReady reports whether the VM has a Docker bridge to forward to yet. On a first run Terraform
// creates it after the VM starts. A failed probe counts as ready, so ConfigureGuest can report the error.
func (n *ColimaNetworkManager) GuestNetworkReady() bool {
	if n.configHandler.GetString("workstation.address") == "" || n.configHandler.GetString("platform") == "incus" {
		return true
	}
	profileName := fmt.Sprintf("windsor-%s", n.configHandler.GetContext())
	output, err := n.shell.ExecSilentWithTimeout(
		"colima",
		[]string{"ssh", "--profile", profileName, "--", "sh", "-c", "ls /sys/class/net"},
		5*time.Second,
	)
	if err != nil {
		return true
	}
	for _, iface := range strings.FieldsFunc(output, func(r rune) bool { return r == '\n' }) {
		if _, err := validateBridgeInterface(iface); err == nil {
			return true
		}
	}
	return false
}

// RevertGuest removes the FORWARD rule that ConfigureGuest added in the VM. It returns nil if the VM can't
// be probed or has no bridge. On platform incus it skips the probe and goes straight to the delete.
func (n *ColimaNetworkManager) RevertGuest() error {
	if n.configHandler.GetString("workstation.address") == "" {
		return nil
	}

	platform := n.configHandler.GetString("platform")
	networkCIDR := n.configHandler.GetString("network.cidr_block", constants.DefaultNetworkCIDR)
	if platform == "incus" {
		return n.removeForwardingRule(networkCIDR, virt.IncusNetworkName)
	}

	contextName := n.configHandler.GetContext()
	profileName := fmt.Sprintf("windsor-%s", contextName)
	output, err := n.shell.ExecSilentWithTimeout(
		"colima",
		[]string{"ssh", "--profile", profileName, "--", "sh", "-c", "ls /sys/class/net"},
		5*time.Second,
	)
	if err != nil {
		return nil
	}
	var dockerBridgeInterface string
	for _, iface := range strings.FieldsFunc(output, func(r rune) bool { return r == '\n' }) {
		canonical, err := validateBridgeInterface(iface)
		if err != nil {
			continue
		}
		dockerBridgeInterface = canonical
		break
	}
	if dockerBridgeInterface == "" {
		return nil
	}
	return n.removeForwardingRule(networkCIDR, dockerBridgeInterface)
}

// =============================================================================
// Private Methods
// =============================================================================

// configureDockerForwarding forwards col0 traffic to the first valid br- interface in the VM. It errors if
// there isn't one, and only that first bridge gets a rule.
func (n *ColimaNetworkManager) configureDockerForwarding(networkCIDR string) error {
	contextName := n.configHandler.GetContext()
	profileName := fmt.Sprintf("windsor-%s", contextName)

	output, err := n.shell.ExecSilentWithTimeout(
		"colima",
		[]string{"ssh", "--profile", profileName, "--", "sh", "-c", "ls /sys/class/net"},
		5*time.Second,
	)
	if err != nil {
		return werror.Wrap(err, "error executing command to list network interfaces")
	}

	var dockerBridgeInterface string
	for _, iface := range strings.FieldsFunc(output, func(r rune) bool { return r == '\n' }) {
		canonical, err := validateBridgeInterface(iface)
		if err != nil {
			continue
		}
		dockerBridgeInterface = canonical
		break
	}
	if dockerBridgeInterface == "" {
		return fmt.Errorf("error: no docker bridge interface found")
	}

	return n.setupForwardingRule(networkCIDR, dockerBridgeInterface)
}

// configureIncusNetwork gives the Incus network the first address after the CIDR's base as its gateway,
// keeping the CIDR's prefix length. It runs through colima ssh.
func (n *ColimaNetworkManager) configureIncusNetwork(networkCIDR string) error {
	_, ipNet, err := net.ParseCIDR(networkCIDR)
	if err != nil {
		return werror.Wrap(err, "error parsing network CIDR")
	}

	contextName := n.configHandler.GetContext()
	profileName := fmt.Sprintf("windsor-%s", contextName)
	ones, _ := ipNet.Mask.Size()
	gatewayIP := incrementIP(ipNet.IP).String()
	command := fmt.Sprintf("incus network set %s ipv4.address=%s/%d", virt.IncusNetworkName, gatewayIP, ones)
	_, err = n.shell.ExecSilentWithTimeout(
		"colima",
		[]string{"ssh", "--profile", profileName, "--", "sh", "-c", command},
		15*time.Second,
	)
	if err != nil {
		return werror.Wrap(err, "error setting incus network address")
	}

	return nil
}

// removeForwardingRule deletes the rule setupForwardingRule added. A missing rule (exit code 1) isn't an
// error, and neither is any failure to find the host IP. IP forwarding stays on.
func (n *ColimaNetworkManager) removeForwardingRule(networkCIDR, outputInterface string) error {
	cidr, err := validateCIDR(networkCIDR)
	if err != nil {
		return err
	}
	hostIP, err := n.getHostIP()
	if err != nil {
		return nil
	}
	contextName := n.configHandler.GetContext()
	profileName := fmt.Sprintf("windsor-%s", contextName)
	deleteCommand := fmt.Sprintf("sudo iptables -t filter -D FORWARD -i col0 -o %s -s %s -d %s -j ACCEPT 2>/dev/null </dev/null", outputInterface, hostIP, cidr)
	_, err = n.shell.ExecSilentWithTimeout(
		"colima",
		[]string{"ssh", "--profile", profileName, "--", "sh", "-c", deleteCommand},
		10*time.Second,
	)
	if err != nil && !isExitCode(err, 1) {
		return werror.Wrap(err, "error removing iptables rule")
	}
	return nil
}

// setupForwardingRule enables IP forwarding in the VM and accepts col0 traffic from the host IP to the
// CIDR. The rule is appended only if iptables -C fails, whatever the reason for the failure.
func (n *ColimaNetworkManager) setupForwardingRule(networkCIDR, outputInterface string) error {
	cidr, err := validateCIDR(networkCIDR)
	if err != nil {
		return err
	}
	hostIP, err := n.getHostIP()
	if err != nil {
		return werror.Wrap(err, "error getting host IP")
	}
	contextName := n.configHandler.GetContext()
	profileName := fmt.Sprintf("windsor-%s", contextName)
	_, err = n.shell.ExecSilentWithTimeout(
		"colima",
		[]string{"ssh", "--profile", profileName, "--", "sh", "-c", "sudo sysctl -w net.ipv4.ip_forward=1 2>/dev/null </dev/null"},
		10*time.Second,
	)
	if err != nil {
		return werror.Wrap(err, "error enabling IP forwarding in VM")
	}

	checkCommand := fmt.Sprintf("sudo iptables -t filter -C FORWARD -i col0 -o %s -s %s -d %s -j ACCEPT 2>/dev/null </dev/null", outputInterface, hostIP, cidr)
	_, err = n.shell.ExecSilentWithTimeout(
		"colima",
		[]string{"ssh", "--profile", profileName, "--", "sh", "-c", checkCommand},
		10*time.Second,
	)
	if err != nil {
		addCommand := fmt.Sprintf("sudo iptables -t filter -A FORWARD -i col0 -o %s -s %s -d %s -j ACCEPT 2>/dev/null </dev/null", outputInterface, hostIP, cidr)
		_, addErr := n.shell.ExecSilentWithTimeout(
			"colima",
			[]string{"ssh", "--profile", profileName, "--", "sh", "-c", addCommand},
			10*time.Second,
		)
		if addErr != nil {
			return werror.Wrap(addErr, "error setting iptables rule")
		}
	}

	return nil
}

// getHostIP returns the host's address on the interface whose subnet contains workstation.address. It
// errors if no interface does, or if an interface checked before the match can't be read.
func (n *ColimaNetworkManager) getHostIP() (string, error) {
	guestAddress := n.configHandler.GetString("workstation.address")
	if guestAddress == "" {
		return "", fmt.Errorf("guest address is required")
	}

	guestIPAddr := net.ParseIP(guestAddress)
	if guestIPAddr == nil {
		return "", fmt.Errorf("invalid guest IP address")
	}

	interfaces, err := n.networkInterfaceProvider.Interfaces()
	if err != nil {
		return "", werror.Wrap(err, "failed to get network interfaces")
	}

	for _, iface := range interfaces {
		addrs, err := n.networkInterfaceProvider.InterfaceAddrs(iface)
		if err != nil {
			return "", werror.Wrap(err, "failed to get addresses for interface %s", iface.Name)
		}

		for _, addr := range addrs {
			var ipNet *net.IPNet
			switch v := addr.(type) {
			case *net.IPNet:
				ipNet = v
			case *net.IPAddr:
				ipNet = &net.IPNet{IP: v.IP, Mask: v.IP.DefaultMask()}
			}

			if ipNet != nil && ipNet.Contains(guestIPAddr) {
				return ipNet.IP.String(), nil
			}
		}
	}

	return "", fmt.Errorf("failed to find host IP in the same subnet as guest IP")
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time check that ColimaNetworkManager implements NetworkManager.
var _ NetworkManager = (*ColimaNetworkManager)(nil)

// =============================================================================
// Helpers
// =============================================================================

// isExitCode reports whether err wraps an *exec.ExitError with the given exit code. A nil or unrelated
// error is false.
func isExitCode(err error, code int) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode() == code
	}
	return false
}
