// The ColimaNetworkManager is the network manager for a Colima VM.
// It extends the base network manager with the network setup of the guest VM.
// It runs commands in the VM with colima ssh to find the Docker bridge interface.
// It sets iptables rules that forward traffic from the host network to that interface.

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

// ColimaNetworkManager is the NetworkManager for a Colima VM.
type ColimaNetworkManager struct {
	BaseNetworkManager
	networkInterfaceProvider NetworkInterfaceProvider
}

// =============================================================================
// Constructor
// =============================================================================

// NewColimaNetworkManager returns a ColimaNetworkManager for rt. It panics when rt or the provider is nil.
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

// ConfigureGuest forwards guest traffic in the Colima VM to the Docker bridge, or to the Incus network on platform incus.
// It does nothing when workstation.address is empty.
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

// GuestNetworkReady reports whether the VM has a Docker bridge interface to forward to.
// On a first run, Terraform creates the bridge after the VM starts, so it is false until then.
// It is always true on platform incus and when workstation.address is empty.
// A failed probe counts as true, so ConfigureGuest reports its own errors.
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

// RevertGuest removes the iptables FORWARD rule in the VM that ConfigureGuest installed.
// It finds the Docker bridge as ConfigureGuest does, and then deletes the rule.
// It returns nil when the rule, the bridge, or the VM is absent.
// It does nothing when workstation.address is empty.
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

// configureDockerForwarding sets up iptables forwarding from col0 to the Docker bridge interface.
// Host IP is resolved from config (workstation.address) via getHostIP. Uses colima ssh to run commands in the VM.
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

// configureIncusNetwork configures the Incus bridge network with the specified CIDR
// It calculates the gateway IP (first IP in the CIDR) and sets it on incusbr0 using the CIDR mask from the config
// Uses colima ssh to execute the command directly, avoiding SSH session creation issues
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

// removeForwardingRule deletes the iptables FORWARD rule that setupForwardingRule installed.
// It returns nil when the host IP is absent, because the VM bridge is gone.
// iptables -D exits 1 when the rule is absent, so exit code 1 is not an error.
// IP forwarding stays on, because other workloads in the VM can need it.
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

// setupForwardingRule sets up iptables forwarding from col0 to the specified output interface.
// Host IP is resolved from config (workstation.address) via getHostIP.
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

// getHostIP returns the host IP that shares the same subnet as the guest. Guest address is read from config (workstation.address).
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

// ColimaNetworkManager implements NetworkManager.
var _ NetworkManager = (*ColimaNetworkManager)(nil)

// =============================================================================
// Helpers
// =============================================================================

// isExitCode checks if an error is an ExitError with the specified exit code.
// It unwraps the error chain to find the underlying ExitError.
// For iptables -C, exit code 1 means the rule doesn't exist (expected case).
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
