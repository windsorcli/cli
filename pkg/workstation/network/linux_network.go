//go:build linux
// +build linux

// Linux host networking for clusters that run in a VM. Routes to the cluster network, persisted with
// systemd-networkd or NetworkManager, and resolves the cluster domain with a systemd-resolved drop-in.
// Changes need sudo.

package network

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Constants
// =============================================================================

// systemdResolvedNotRunningHint tells the user what to do when systemd-resolved isn't active.
const systemdResolvedNotRunningHint = "Run 'sudo systemctl enable --now systemd-resolved', then run 'windsor configure network' again. If your distribution does not include systemd-resolved, configure your resolver to send *.<domain> queries to the DNS address."

// systemdResolvedSymlinkHint tells the user how to point /etc/resolv.conf back at the resolved stub.
const systemdResolvedSymlinkHint = "Run 'sudo ln -sf /run/systemd/resolve/stub-resolv.conf /etc/resolv.conf', then run 'windsor configure network' again. If NetworkManager writes /etc/resolv.conf again, set 'dns=systemd-resolved' in /etc/NetworkManager/conf.d/dns.conf and reload NetworkManager."

// =============================================================================
// Public Methods
// =============================================================================

// ConfigureHostRoute adds a route to the cluster network via the VM and persists it with systemd-networkd
// or NetworkManager. Persisting is best effort and only warns, so the live route may not survive a reboot.
func (n *BaseNetworkManager) ConfigureHostRoute(ctx context.Context) error {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" {
		networkCIDR = constants.DefaultNetworkCIDR
	}
	guestIP := n.configHandler.GetString("workstation.address")
	if guestIP == "" {
		return fmt.Errorf("guest address is required")
	}

	routeInKernel, err := n.linuxRouteInKernel(networkCIDR, guestIP)
	if err != nil {
		return err
	}

	if !routeInKernel {
		if err := presenter.Track(ctx, "network:route", "Configuring host route", func(ctx context.Context) error {
			n.warnIfPrivilegeNeeded(ctx)
			if out, err := n.shell.ExecSudo("Adding host route", "ip", "route", "add", networkCIDR, "via", guestIP); err != nil {
				return werror.Wrap(err, "failed to add route, output: %s", out)
			}
			return nil
		}); err != nil {
			return err
		}
	}

	if err := n.persistLinuxHostRoute(networkCIDR, guestIP); err != nil {
		presenter.Warn(ctx, fmt.Sprintf("host route to %s installed but will not survive reboot on this system (%v). After every reboot, run 'windsor configure network' again.", guestIP, err))
	}

	return nil
}

// ConfigureDNS writes a systemd-resolved drop-in that sends dns.domain lookups to the cluster DNS server.
// It errors unless resolved is active and /etc/resolv.conf links to its stub. A matching drop-in is a
// no-op.
func (n *BaseNetworkManager) ConfigureDNS(ctx context.Context) error {
	domain := n.configHandler.GetString("dns.domain")
	if domain == "" {
		return werror.New("DNS domain is not configured", dnsDomainHint, nil)
	}
	if err := validateDomain(domain); err != nil {
		return err
	}

	dnsIP := n.effectiveResolverIP()
	if dnsIP == "" {
		return werror.New("DNS address is not configured", dnsAddressHint, nil)
	}

	if status, err := n.shell.ExecSilent("systemctl", "is-active", "systemd-resolved"); err != nil || strings.TrimSpace(status) != "active" {
		return werror.New("systemd-resolved is not running", systemdResolvedNotRunningHint, nil)
	}

	resolvConf, err := n.shims.ReadLink("/etc/resolv.conf")
	if err != nil || !isSystemdResolvedStubLink(resolvConf) {
		return werror.New("systemd-resolved is active, but /etc/resolv.conf does not point at its stub resolver", systemdResolvedSymlinkHint, nil)
	}

	dropInDir := "/etc/systemd/resolved.conf.d"
	dropInFile := fmt.Sprintf("%s/dns-override-%s.conf", dropInDir, domain)
	expectedContent := fmt.Sprintf("[Resolve]\nDomains=~%s\nDNS=%s\n", domain, dnsIP)

	existingContent, err := n.shims.ReadFile(dropInFile)
	if err == nil && string(existingContent) == expectedContent {
		return nil
	}

	n.dnsChanged = true
	return presenter.Track(ctx, "network:dns", "Configuring DNS", func(ctx context.Context) error {
		n.warnIfPrivilegeNeeded(ctx)
		if _, err := n.shell.ExecSudo("", "mkdir", "-p", dropInDir); err != nil {
			return werror.Wrap(err, "failed to create drop-in directory")
		}
		if err := n.writeFileWithSudo(dropInFile, []byte(expectedContent)); err != nil {
			return werror.Wrap(err, "failed to write DNS configuration")
		}
		if _, err := n.shell.ExecSudo("", "systemctl", "restart", "systemd-resolved"); err != nil {
			return werror.Wrap(err, "failed to restart systemd-resolved")
		}
		if msg := n.networkManagerShadowsResolverWarning(domain); msg != "" {
			presenter.Warn(ctx, msg)
		}
		return nil
	})
}

// =============================================================================
// Private Methods
// =============================================================================

// warnIfPrivilegeNeeded warns that sudo may ask for a password, unless we're already root. It doesn't check
// whether sudo has cached credentials.
func (n *BaseNetworkManager) warnIfPrivilegeNeeded(ctx context.Context) {
	if os.Geteuid() != 0 {
		presenter.Warn(ctx, "This step needs elevated privileges; sudo may ask for your password.")
	}
}

// RevertHostRoute deletes the live route and its persisted copy. A missing live route isn't an error. Note
// that it's a no-op if network.cidr_block is unset, while ConfigureHostRoute falls back to a default.
func (n *BaseNetworkManager) RevertHostRoute() error {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" {
		return nil
	}
	output, err := n.shell.ExecSudo("", "ip", "route", "del", networkCIDR)
	if err != nil && !strings.Contains(output, "No such process") {
		return werror.Wrap(err, "failed to delete host route, output: %s", output)
	}
	if err := n.unpersistLinuxHostRoute(networkCIDR); err != nil {
		return werror.Wrap(err, "failed to remove persistent host route")
	}
	return nil
}

// RevertDNS removes the drop-in for dns.domain and restarts systemd-resolved. A missing file is fine, but
// the restart runs anyway and its failure is returned.
func (n *BaseNetworkManager) RevertDNS() error {
	domain := n.configHandler.GetString("dns.domain")
	if domain == "" {
		return nil
	}
	if err := validateDomain(domain); err != nil {
		return err
	}
	dropInFile := fmt.Sprintf("/etc/systemd/resolved.conf.d/dns-override-%s.conf", domain)
	if _, err := n.shell.ExecSudo("", "rm", "-f", dropInFile); err != nil {
		return werror.Wrap(err, "failed to remove DNS drop-in")
	}
	if _, err := n.shell.ExecSudo("", "systemctl", "restart", "systemd-resolved"); err != nil {
		return werror.Wrap(err, "failed to restart systemd-resolved")
	}
	return nil
}

// FlushDNS does nothing on Linux. ConfigureDNS already restarts systemd-resolved when it changes the
// drop-in.
func (n *BaseNetworkManager) FlushDNS(ctx context.Context) error {
	return nil
}

// isSystemdResolvedStubLink reports whether a resolv.conf link target is systemd-resolved's stub. Only the
// two exact spellings, relative and absolute, match.
func isSystemdResolvedStubLink(target string) bool {
	return target == "../run/systemd/resolve/stub-resolv.conf" ||
		target == "/run/systemd/resolve/stub-resolv.conf"
}

// needsPrivilegeForResolver reports whether the drop-in for dns.domain is unreadable or differs from what
// ConfigureDNS would write. It's false if resolv.conf doesn't link to the resolved stub.
func (n *BaseNetworkManager) needsPrivilegeForResolver(desiredIP string) bool {
	domain := n.configHandler.GetString("dns.domain")
	if domain == "" {
		return false
	}
	if err := validateDomain(domain); err != nil {
		return false
	}
	resolvConf, err := n.shims.ReadLink("/etc/resolv.conf")
	if err != nil || !isSystemdResolvedStubLink(resolvConf) {
		return false
	}
	dropInFile := fmt.Sprintf("/etc/systemd/resolved.conf.d/dns-override-%s.conf", domain)
	existingContent, err := n.shims.ReadFile(dropInFile)
	if err != nil {
		return true
	}
	expectedContent := fmt.Sprintf("[Resolve]\nDomains=~%s\nDNS=%s\n", domain, desiredIP)
	return string(existingContent) != expectedContent
}

// networkManagerShadowsResolverWarning returns a warning if an active NetworkManager has dns=default or no
// dns= set, as it can then overwrite resolv.conf. Later conf.d files win. It returns "" otherwise.
func (n *BaseNetworkManager) networkManagerShadowsResolverWarning(domain string) string {
	status, err := n.shell.ExecSilent("systemctl", "is-active", "NetworkManager")
	if err != nil || strings.TrimSpace(status) != "active" {
		return ""
	}

	paths := []string{"/etc/NetworkManager/NetworkManager.conf"}
	if matches, _ := n.shims.Glob("/etc/NetworkManager/conf.d/*.conf"); len(matches) > 0 {
		paths = append(paths, matches...)
	}
	dnsSetting := ""
	for _, p := range paths {
		if v, ok := readNetworkManagerMainDNS(n.shims.ReadFile, p); ok {
			dnsSetting = v
		}
	}

	if dnsSetting != "" && dnsSetting != "default" {
		return ""
	}
	return fmt.Sprintf("\n⚠ NetworkManager is configured with 'dns=default' (or unset). NM will rewrite /etc/resolv.conf directly, which can shadow the systemd-resolved drop-in this command just wrote. If '*.%s' fails to resolve after this, add 'dns=systemd-resolved' to /etc/NetworkManager/conf.d/dns.conf and run 'sudo systemctl reload NetworkManager'.", domain)
}

// readNetworkManagerMainDNS returns the first dns= value in the [main] section of an NM config file. Keys
// in other sections are ignored, and an unreadable file counts as not found.
func readNetworkManagerMainDNS(readFile func(string) ([]byte, error), path string) (value string, found bool) {
	data, err := readFile(path)
	if err != nil {
		return "", false
	}
	inMain := false
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inMain = line == "[main]"
			continue
		}
		if !inMain {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) == 2 && strings.TrimSpace(parts[0]) == "dns" {
			return strings.TrimSpace(parts[1]), true
		}
	}
	return "", false
}

// linuxRouteInKernel reports whether `ip route show` for the CIDR mentions guestIP. It's a substring match,
// so 10.0.0.1 also matches a route via 10.0.0.10.
func (n *BaseNetworkManager) linuxRouteInKernel(networkCIDR, guestIP string) (bool, error) {
	output, err := n.shell.ExecSilent("ip", "route", "show", networkCIDR)
	if err != nil {
		return false, werror.Wrap(err, "failed to check if route exists")
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, guestIP) {
			return true, nil
		}
	}
	return false, nil
}

// persistLinuxHostRoute saves the route with systemd-networkd if it's active, otherwise with
// NetworkManager. It errors if neither is active, and doesn't fall back if the networkd write fails.
func (n *BaseNetworkManager) persistLinuxHostRoute(networkCIDR, guestIP string) error {
	if status, err := n.shell.ExecSilent("systemctl", "is-active", "systemd-networkd"); err == nil && strings.TrimSpace(status) == "active" {
		return n.writeNetworkdHostRouteDropIn(networkCIDR, guestIP)
	}
	if status, err := n.shell.ExecSilent("systemctl", "is-active", "NetworkManager"); err == nil && strings.TrimSpace(status) == "active" {
		return n.addNetworkManagerPersistentRoute(networkCIDR, guestIP)
	}
	return fmt.Errorf("no systemd-networkd or NetworkManager detected")
}

// writeNetworkdHostRouteDropIn writes a per-context .network file with the route and reloads networkd. Note
// that it matches every interface (Name=*). An identical file skips both the write and the reload.
func (n *BaseNetworkManager) writeNetworkdHostRouteDropIn(networkCIDR, guestIP string) error {
	contextName := n.configHandler.GetContext()
	if contextName == "" {
		contextName = "default"
	}
	path := fmt.Sprintf("/etc/systemd/network/windsor-%s.network", contextName)
	content := fmt.Sprintf("[Match]\nName=*\n\n[Route]\nDestination=%s\nGateway=%s\n", networkCIDR, guestIP)
	existing, readErr := n.shims.ReadFile(path)
	if readErr == nil && string(existing) == content {
		return nil
	}
	if err := n.writeFileWithSudo(path, []byte(content)); err != nil {
		return werror.Wrap(err, "failed to write systemd-networkd drop-in")
	}
	if _, err := n.shell.ExecSudo("", "networkctl", "reload"); err != nil {
		return werror.Wrap(err, "failed to reload systemd-networkd")
	}
	return nil
}

// addNetworkManagerPersistentRoute appends the route to the first active connection's ipv4.routes. It skips
// the add if the CIDR and gateway both appear anywhere in the current value.
func (n *BaseNetworkManager) addNetworkManagerPersistentRoute(networkCIDR, guestIP string) error {
	conn, err := n.firstActiveNetworkManagerConnection()
	if err != nil {
		return err
	}
	current, err := n.shell.ExecSilent("nmcli", "-t", "-f", "ipv4.routes", "connection", "show", conn)
	if err == nil && strings.Contains(current, networkCIDR) && strings.Contains(current, guestIP) {
		return nil
	}
	if _, err := n.shell.ExecSudo("", "nmcli", "connection", "modify", conn, "+ipv4.routes", networkCIDR+" "+guestIP); err != nil {
		return werror.Wrap(err, "nmcli connection modify failed")
	}
	return nil
}

// firstActiveNetworkManagerConnection returns the name of the first active NM connection. That isn't
// necessarily the one that reaches the VM.
func (n *BaseNetworkManager) firstActiveNetworkManagerConnection() (string, error) {
	output, err := n.shell.ExecSilent("nmcli", "-t", "-f", "NAME", "connection", "show", "--active")
	if err != nil {
		return "", werror.Wrap(err, "nmcli connection show failed")
	}
	for _, line := range strings.Split(output, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			return name, nil
		}
	}
	return "", fmt.Errorf("no active NetworkManager connection")
}

// unpersistLinuxHostRoute removes the networkd file and the route on the first active NM connection.
// Failures of the reload and of nmcli are ignored, including "no such route".
func (n *BaseNetworkManager) unpersistLinuxHostRoute(networkCIDR string) error {
	contextName := n.configHandler.GetContext()
	if contextName == "" {
		contextName = "default"
	}
	path := fmt.Sprintf("/etc/systemd/network/windsor-%s.network", contextName)
	if _, err := n.shims.Stat(path); err == nil {
		if _, err := n.shell.ExecSudo("", "rm", "-f", path); err != nil {
			return werror.Wrap(err, "failed to remove systemd-networkd drop-in")
		}
		_, _ = n.shell.ExecSudo("", "networkctl", "reload")
	}
	if status, err := n.shell.ExecSilent("systemctl", "is-active", "NetworkManager"); err == nil && strings.TrimSpace(status) == "active" {
		if conn, err := n.firstActiveNetworkManagerConnection(); err == nil {
			_, _ = n.shell.ExecSudo("", "nmcli", "connection", "modify", conn, "-ipv4.routes", networkCIDR)
		}
	}
	return nil
}

// needsPrivilegeForHostRoute reports whether the live route still has to be added. It's false if the CIDR
// or guest address is unset, or if the route check fails.
func (n *BaseNetworkManager) needsPrivilegeForHostRoute(guestAddress string) bool {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" || guestAddress == "" {
		return false
	}
	inKernel, err := n.linuxRouteInKernel(networkCIDR, guestAddress)
	if err != nil {
		return false
	}
	return !inKernel
}
