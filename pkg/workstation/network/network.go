// Local network setup shared by every OS: the NetworkManager interface, its base implementation and input
// validation. The host route and DNS methods live in per-OS files behind build tags, and much config ends
// up in commands run as root, so validate it first.

package network

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Constants
// =============================================================================

// dnsDomainHint tells the user how to fix a missing DNS domain.
const dnsDomainHint = "Set dns.domain in the context configuration."

// dnsAddressHint tells the user how to fix a missing DNS address.
const dnsAddressHint = "Set workstation.dns.address in the context configuration."

// =============================================================================
// Types
// =============================================================================

// NetworkManager sets up and tears down the host and guest networking for a local cluster.
type NetworkManager interface {
	// ConfigureHostRoute routes the host to the cluster network.
	ConfigureHostRoute(ctx context.Context) error
	// ConfigureGuest sets up forwarding inside the guest VM, if there is one.
	ConfigureGuest() error
	// ConfigureDNS points the host resolver at the cluster DNS for dns.domain.
	ConfigureDNS(ctx context.Context) error
	// RevertHostRoute undoes ConfigureHostRoute.
	RevertHostRoute() error
	// RevertGuest undoes ConfigureGuest.
	RevertGuest() error
	// RevertDNS undoes ConfigureDNS.
	RevertDNS() error
	// FlushDNS clears the host's DNS cache, where the OS needs it.
	FlushDNS(ctx context.Context) error
	// NeedsPrivilegeForCluster reports whether a host route still has to be added.
	NeedsPrivilegeForCluster() bool
	// GuestNetworkReady reports whether ConfigureGuest has a network to forward to.
	GuestNetworkReady() bool
	// NeedsPrivilegeForDNS reports whether the host resolver needs a change.
	NeedsPrivilegeForDNS() bool
	// IsHostRouteInstalled reports host route state, so 'windsor down' can flag what's left behind.
	IsHostRouteInstalled() bool
	// IsResolverInstalled reports resolver state, so 'windsor down' can flag what's left behind.
	IsResolverInstalled() bool
	// DNSChanged reports whether ConfigureDNS changed the resolver config in this run.
	DNSChanged() bool
}

// BaseNetworkManager is the NetworkManager for setups with no guest network of their own.
type BaseNetworkManager struct {
	shell                    shell.Shell
	configHandler            config.ConfigHandler
	shims                    *Shims
	networkInterfaceProvider NetworkInterfaceProvider
	dnsChanged               bool
}

// =============================================================================
// Constructor
// =============================================================================

// NewBaseNetworkManager returns a BaseNetworkManager for rt. It panics if rt, its shell or its config
// handler is nil.
func NewBaseNetworkManager(rt *runtime.Runtime) *BaseNetworkManager {
	if rt == nil {
		panic("runtime is required")
	}
	if rt.Shell == nil {
		panic("shell is required on runtime")
	}
	if rt.ConfigHandler == nil {
		panic("config handler is required on runtime")
	}

	return &BaseNetworkManager{
		shell:         rt.Shell,
		configHandler: rt.ConfigHandler,
		shims:         NewShims(),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// ConfigureGuest does nothing, since there's no guest VM to set up here. ColimaNetworkManager overrides it.
func (n *BaseNetworkManager) ConfigureGuest() error {
	return nil
}

// RevertGuest does nothing. ColimaNetworkManager shadows it to remove its forwarding rule.
func (n *BaseNetworkManager) RevertGuest() error {
	return nil
}

// DNSChanged reports whether ConfigureDNS found the resolver config out of date and went to rewrite it.
// It's set before the write, so it stays true even if the write then fails.
func (n *BaseNetworkManager) DNSChanged() bool {
	return n.dnsChanged
}

// NeedsPrivilegeForCluster reports whether a host route still has to be added. Only the colima runtime can
// need one. A failed route check counts as false and is left for ConfigureHostRoute to report.
func (n *BaseNetworkManager) NeedsPrivilegeForCluster() bool {
	if n.configHandler.GetString("workstation.runtime") != "colima" {
		return false
	}
	guestAddress := n.configHandler.GetString("workstation.address")
	if guestAddress == "" {
		return false
	}
	return n.needsPrivilegeForHostRoute(guestAddress)
}

// GuestNetworkReady always reports true, because there's no guest network to wait for. ColimaNetworkManager
// overrides it.
func (n *BaseNetworkManager) GuestNetworkReady() bool {
	return true
}

// NeedsPrivilegeForDNS reports whether the host resolver needs a change for dns.domain. It's false if the
// domain or resolver IP is unset. What counts as a failed check differs per OS.
func (n *BaseNetworkManager) NeedsPrivilegeForDNS() bool {
	if n.configHandler.GetString("dns.domain") == "" {
		return false
	}
	desiredIP := n.effectiveResolverIP()
	if desiredIP == "" {
		return false
	}
	return n.needsPrivilegeForResolver(desiredIP)
}

// IsHostRouteInstalled reports whether no host route needs adding, on the colima runtime only. Note that
// it's also true if network.cidr_block is unset or the route check fails.
func (n *BaseNetworkManager) IsHostRouteInstalled() bool {
	if n.configHandler.GetString("workstation.runtime") != "colima" {
		return false
	}
	guestAddress := n.configHandler.GetString("workstation.address")
	if guestAddress == "" {
		return false
	}
	return !n.needsPrivilegeForHostRoute(guestAddress)
}

// IsResolverInstalled reports whether the host resolver needs no change for dns.domain. It's false if the
// domain or resolver IP is unset. Some failed checks still count as installed.
func (n *BaseNetworkManager) IsResolverInstalled() bool {
	if n.configHandler.GetString("dns.domain") == "" {
		return false
	}
	desiredIP := n.effectiveResolverIP()
	if desiredIP == "" {
		return false
	}
	return !n.needsPrivilegeForResolver(desiredIP)
}

// =============================================================================
// Private Methods
// =============================================================================

// isLocalhostMode reports whether the runtime is docker-desktop, where the cluster is reached on localhost.
func (n *BaseNetworkManager) isLocalhostMode() bool {
	return n.configHandler.GetString("workstation.runtime") == "docker-desktop"
}

// validateDomain allows only letters, digits, hyphen and dot, with no empty labels, so a domain is safe in
// commands and paths under sudo, where ".." would escape a directory. An empty domain is rejected too.
func validateDomain(domain string) error {
	for _, r := range domain {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '.' {
			continue
		}
		return fmt.Errorf("invalid DNS domain %q: must contain only letters, digits, hyphen, and dot", domain)
	}
	if slices.Contains(strings.Split(domain, "."), "") {
		return fmt.Errorf("invalid DNS domain %q: contains empty label", domain)
	}
	return nil
}

// validateCIDR parses cidr and returns its canonical network form, with host bits dropped. Put the result,
// not the raw config value, into shell or PowerShell strings.
func validateCIDR(cidr string) (string, error) {
	_, network, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", werror.Wrap(err, "invalid CIDR %q", cidr)
	}
	return network.String(), nil
}

// validateIPAddress parses an IPv4 or IPv6 literal and returns its canonical form. Put the result, not the
// raw config value, into shell or PowerShell strings.
func validateIPAddress(ip string) (string, error) {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return "", fmt.Errorf("invalid IP address %q", ip)
	}
	return parsed.String(), nil
}

// validateBridgeInterface accepts a Docker bridge name: a "br-" prefix, at most 15 bytes, and only
// [A-Za-z0-9_.-]. Names come from the guest VM, so this keeps them from injecting into sh -c.
func validateBridgeInterface(iface string) (string, error) {
	if !strings.HasPrefix(iface, "br-") {
		return "", fmt.Errorf("invalid bridge interface %q: must begin with %q", iface, "br-")
	}
	if len(iface) > 15 {
		return "", fmt.Errorf("invalid bridge interface %q: exceeds IFNAMSIZ (15 bytes)", iface)
	}
	for _, r := range iface {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return "", fmt.Errorf("invalid bridge interface %q: contains disallowed character %q", iface, r)
	}
	return iface, nil
}

// writeFileWithSudo stages content in a private temp dir, then moves it to destPath with sudo and sets mode
// 0644. Note that mv keeps the file's owner, so it stays owned by the calling user, not root.
func (n *BaseNetworkManager) writeFileWithSudo(destPath string, content []byte) error {
	tempDir, err := n.shims.MkdirTemp("", "windsor-net-")
	if err != nil {
		return werror.Wrap(err, "failed to create temp directory")
	}
	defer n.shims.RemoveAll(tempDir)

	tempPath := filepath.Join(tempDir, "drop-in")
	if err := n.shims.WriteFile(tempPath, content, 0644); err != nil {
		return werror.Wrap(err, "failed to stage file")
	}

	if _, err := n.shell.ExecSudo("", "mv", tempPath, destPath); err != nil {
		return werror.Wrap(err, "failed to install file")
	}

	if _, err := n.shell.ExecSudo("", "chmod", "0644", destPath); err != nil {
		return werror.Wrap(err, "failed to set file mode")
	}

	return nil
}

// effectiveResolverIP returns workstation.dns.address, falling back to 127.0.0.1 on docker-desktop only. It
// returns "" otherwise, and doesn't validate the value.
func (n *BaseNetworkManager) effectiveResolverIP() string {
	if v := n.configHandler.GetString("workstation.dns.address"); v != "" {
		return v
	}
	if n.isLocalhostMode() {
		return "127.0.0.1"
	}
	return ""
}

// incrementIP returns the IPv4 address after ip. It may modify ip's backing array, and it isn't meant for
// IPv6.
func incrementIP(ip net.IP) net.IP {
	ip = ip.To4()
	for j := len(ip) - 1; j >= 0; j-- {
		ip[j]++
		if ip[j] > 0 {
			break
		}
	}
	return ip
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time check that BaseNetworkManager implements NetworkManager.
var _ NetworkManager = (*BaseNetworkManager)(nil)
