//go:build darwin
// +build darwin

// macOS host networking for clusters that run in a VM. Sets up a route to the cluster network and a
// resolver entry for the cluster domain, and removes them on revert. Changes need sudo, so setup
// checks the current state first and skips anything that's already in place.

package network

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Public Methods
// =============================================================================

// ConfigureHostRoute adds a route from the host to the cluster network via the VM, and persists it
// with networksetup so it survives a reboot. Persisting is best effort and only warns on failure.
// Note that if the VM's address changes, the old persisted route is not cleaned up.
func (n *BaseNetworkManager) ConfigureHostRoute(ctx context.Context) error {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" {
		networkCIDR = constants.DefaultNetworkCIDR
	}
	guestIP := n.configHandler.GetString("workstation.address")
	if guestIP == "" {
		return fmt.Errorf("guest address is required")
	}

	routeInKernel, err := n.macOSRouteInKernel(networkCIDR, guestIP)
	if err != nil {
		return err
	}

	service, getRoutesOutput, err := n.macOSPrimaryServiceAndRoutes()
	if err != nil {
		// No service to persist the route on, so settle for a live route.
		if routeInKernel {
			presenter.Warn(ctx, fmt.Sprintf("host route to %s will not survive reboot on this system: %v", guestIP, err))
			return nil
		}
		return presenter.Track(ctx, "network:route", "Configuring host route", func(ctx context.Context) error {
			n.warnIfPrivilegeNeeded(ctx)
			if out, addErr := n.shell.ExecSudo("Adding host route", "route", "-nv", "add", "-net", networkCIDR, guestIP); addErr != nil {
				return werror.Wrap(addErr, "failed to add route, output: %s", out)
			}
			presenter.Warn(ctx, fmt.Sprintf("host route to %s installed but will not survive reboot on this system: %v", guestIP, err))
			return nil
		})
	}

	routePersistent := macOSRouteAlreadyPersistent(getRoutesOutput, networkCIDR, guestIP)

	if routeInKernel && routePersistent {
		return nil
	}

	return presenter.Track(ctx, "network:route", "Configuring host route", func(ctx context.Context) error {
		n.warnIfPrivilegeNeeded(ctx)
		if !routeInKernel {
			if out, err := n.shell.ExecSudo("Adding host route", "route", "-nv", "add", "-net", networkCIDR, guestIP); err != nil {
				return werror.Wrap(err, "failed to add route, output: %s", out)
			}
		}
		if routePersistent {
			return nil
		}
		args, err := macOSSetAdditionalRoutesArgs(service, getRoutesOutput, networkCIDR, guestIP)
		if err != nil {
			presenter.Warn(ctx, fmt.Sprintf("host route to %s installed but persistence step skipped: %v", guestIP, err))
			return nil
		}
		if _, err := n.shell.ExecSudo("Persisting host route", "networksetup", args...); err != nil {
			presenter.Warn(ctx, fmt.Sprintf("host route to %s installed but persistence step failed: %v", guestIP, err))
		}
		return nil
	})
}

// ConfigureDNS writes /etc/resolver/<domain> so macOS sends lookups for the cluster domain to the
// cluster's DNS server. It's a no-op if the file already has the right nameserver. Otherwise the
// file is overwritten, even if we didn't create it.
func (n *BaseNetworkManager) ConfigureDNS(ctx context.Context) error {
	tld := n.configHandler.GetString("dns.domain")
	if tld == "" {
		return werror.New("DNS domain is not configured", dnsDomainHint, nil)
	}
	if err := validateDomain(tld); err != nil {
		return err
	}

	dnsIP := n.effectiveResolverIP()
	if dnsIP == "" {
		return werror.New("DNS address is not configured", dnsAddressHint, nil)
	}

	resolverDir := "/etc/resolver"
	resolverFile := fmt.Sprintf("%s/%s", resolverDir, tld)
	content := fmt.Sprintf("nameserver %s\n", dnsIP)

	existingContent, err := n.shims.ReadFile(resolverFile)
	if err == nil && resolverAlreadyConfigured(string(existingContent), dnsIP) {
		return nil
	}

	n.dnsChanged = true
	return presenter.Track(ctx, "network:dns", "Configuring DNS", func(ctx context.Context) error {
		n.warnIfPrivilegeNeeded(ctx)
		if _, err := n.shims.Stat(resolverDir); os.IsNotExist(err) {
			if _, err := n.shell.ExecSudo("", "mkdir", "-p", resolverDir); err != nil {
				return werror.Wrap(err, "Error creating resolver directory")
			}
		}
		if err := n.writeFileWithSudo(resolverFile, []byte(content)); err != nil {
			return werror.Wrap(err, "Error installing resolver file")
		}
		return nil
	})
}

// RevertHostRoute removes the live and persisted routes added by ConfigureHostRoute. Safe to call
// more than once. Note that it's a no-op when network.cidr_block is unset, while ConfigureHostRoute
// falls back to DefaultNetworkCIDR in that case.
func (n *BaseNetworkManager) RevertHostRoute() error {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" {
		return nil
	}
	output, err := n.shell.ExecSudo("", "route", "-nv", "delete", "-net", networkCIDR)
	if err != nil {
		if !strings.Contains(output, "not in table") {
			return werror.Wrap(err, "failed to delete host route, output: %s", output)
		}
	}
	if service, getRoutesOutput, err := n.macOSPrimaryServiceAndRoutes(); err == nil {
		guestIP := n.configHandler.GetString("workstation.address")
		args, removed := macOSRemoveAdditionalRouteArgs(service, getRoutesOutput, networkCIDR, guestIP)
		if removed {
			if _, err := n.shell.ExecSudo("", "networksetup", args...); err != nil {
				return werror.Wrap(err, "Error removing persistent host route")
			}
		}
	}
	return nil
}

// RevertDNS removes /etc/resolver/<domain>. It doesn't check that we created the file.
func (n *BaseNetworkManager) RevertDNS() error {
	tld := n.configHandler.GetString("dns.domain")
	if tld == "" {
		return nil
	}
	if err := validateDomain(tld); err != nil {
		return err
	}
	// Runs as root. tld is safe to use in the path because validateDomain rejects names like "..".
	resolverFile := fmt.Sprintf("/etc/resolver/%s", tld)
	if _, err := n.shell.ExecSudo("", "rm", "-f", resolverFile); err != nil {
		return werror.Wrap(err, "Error removing resolver file")
	}
	return nil
}

// FlushDNS clears the macOS DNS cache. macOS caches failed lookups too, so without this, cluster
// names can keep failing after ConfigureDNS.
func (n *BaseNetworkManager) FlushDNS(ctx context.Context) error {
	return presenter.Track(ctx, "network:dns-flush", "Flushing DNS cache", func(ctx context.Context) error {
		n.warnIfPrivilegeNeeded(ctx)
		if _, err := n.shell.ExecSudo("", "dscacheutil", "-flushcache"); err != nil {
			return werror.Wrap(err, "Error flushing DNS cache")
		}
		if _, err := n.shell.ExecSudo("", "killall", "-HUP", "mDNSResponder"); err != nil {
			return werror.Wrap(err, "Error restarting mDNSResponder")
		}
		return nil
	})
}

// =============================================================================
// Private Methods
// =============================================================================

// warnIfPrivilegeNeeded warns that sudo may prompt for a password. Call it before the first
// ExecSudo in a step.
func (n *BaseNetworkManager) warnIfPrivilegeNeeded(ctx context.Context) {
	if os.Geteuid() != 0 && !n.sudoCached() {
		presenter.Warn(ctx, "This step needs elevated privileges; sudo may ask for your password.")
	}
}

// sudoCached reports whether sudo works without a password prompt. It probes with "sudo -n true",
// so NOPASSWD rules limited to specific commands aren't detected.
func (n *BaseNetworkManager) sudoCached() bool {
	_, err := n.shell.ExecSilent("sudo", "-n", "true")
	return err == nil
}

// macOSRouteInKernel reports whether the routing table already sends networkCIDR to guestIP. "route
// get" falls back to the default route instead of failing, so we have to check the destination. We
// check the gateway too, since a stale route may point at an old VM.
func (n *BaseNetworkManager) macOSRouteInKernel(networkCIDR, guestIP string) (bool, error) {
	networkPrefix := strings.Split(networkCIDR, "/")[0]
	output, err := n.shell.ExecSilent("route", "-n", "get", networkPrefix)
	if err != nil {
		return false, werror.Wrap(err, "failed to check if route exists")
	}
	found := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if parts := strings.SplitN(line, ":", 2); len(parts) == 2 {
			key := strings.ToLower(strings.TrimSpace(parts[0]))
			val := strings.TrimSpace(parts[1])
			found[key] = val
		}
	}
	return strings.TrimSpace(found["destination"]) == networkPrefix && strings.TrimSpace(found["gateway"]) == guestIP, nil
}

// macOSPrimaryServiceAndRoutes returns the network service we persist routes on and the raw output
// of its current additional routes. networksetup stores routes per service (Wi-Fi, Ethernet, etc).
func (n *BaseNetworkManager) macOSPrimaryServiceAndRoutes() (service string, routesOutput string, err error) {
	listOutput, err := n.shell.ExecSilent("networksetup", "-listallnetworkservices")
	if err != nil {
		return "", "", werror.Wrap(err, "failed to list network services")
	}
	service = pickPrimaryNetworkService(listOutput)
	if service == "" {
		return "", "", fmt.Errorf("no enabled network service found")
	}
	routesOutput, err = n.shell.ExecSilent("networksetup", "-getadditionalroutes", service)
	if err != nil {
		return "", "", werror.Wrap(err, "failed to read additional routes for %q", service)
	}
	return service, routesOutput, nil
}

// pickPrimaryNetworkService returns the first enabled service in the networksetup listing, where
// "*" marks a disabled one. This is a heuristic: the first service isn't necessarily the active
// one.
func pickPrimaryNetworkService(listOutput string) string {
	for _, line := range strings.Split(listOutput, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "An asterisk") || strings.HasPrefix(line, "*") {
			continue
		}
		return line
	}
	return ""
}

// parseAdditionalRoutes returns the {dest, mask, gateway} triples from networksetup output. With no
// routes set, networksetup prints a sentence instead, so lines that don't parse are skipped.
func parseAdditionalRoutes(getRoutesOutput string) [][3]string {
	var triples [][3]string
	for _, line := range strings.Split(getRoutesOutput, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && net.ParseIP(fields[0]) != nil && net.ParseIP(fields[2]) != nil {
			triples = append(triples, [3]string{fields[0], fields[1], fields[2]})
		}
	}
	return triples
}

// macOSRouteAlreadyPersistent reports whether the route is already persisted with this exact
// gateway.
func macOSRouteAlreadyPersistent(getRoutesOutput, networkCIDR, guestIP string) bool {
	dest, mask, err := cidrToDestMask(networkCIDR)
	if err != nil {
		return false
	}
	for _, t := range parseAdditionalRoutes(getRoutesOutput) {
		if t[0] == dest && t[1] == mask && t[2] == guestIP {
			return true
		}
	}
	return false
}

// macOSSetAdditionalRoutesArgs returns the networksetup args that persist our route.
// -setadditionalroutes replaces the whole list, so existing routes have to be passed back in or
// they're lost.
func macOSSetAdditionalRoutesArgs(service, getRoutesOutput, networkCIDR, guestIP string) ([]string, error) {
	dest, mask, err := cidrToDestMask(networkCIDR)
	if err != nil {
		return nil, err
	}
	triples := parseAdditionalRoutes(getRoutesOutput)
	triples = append(triples, [3]string{dest, mask, guestIP})
	args := []string{"-setadditionalroutes", service}
	for _, t := range triples {
		args = append(args, t[0], t[1], t[2])
	}
	return args, nil
}

// macOSRemoveAdditionalRouteArgs returns the networksetup args that drop our route and keep the
// rest. An empty guestIP matches any gateway, which covers reverting after the VM's address is gone
// from config. If removed is false there's nothing to do and the caller can skip sudo.
func macOSRemoveAdditionalRouteArgs(service, getRoutesOutput, networkCIDR, guestIP string) (args []string, removed bool) {
	dest, mask, err := cidrToDestMask(networkCIDR)
	if err != nil {
		return nil, false
	}
	original := parseAdditionalRoutes(getRoutesOutput)
	kept := original[:0:0]
	for _, t := range original {
		if t[0] == dest && t[1] == mask && (guestIP == "" || t[2] == guestIP) {
			removed = true
			continue
		}
		kept = append(kept, t)
	}
	if !removed {
		return nil, false
	}
	args = []string{"-setadditionalroutes", service}
	for _, t := range kept {
		args = append(args, t[0], t[1], t[2])
	}
	return args, true
}

// cidrToDestMask splits a CIDR into the address and dotted mask that networksetup expects, e.g.
// 10.5.0.0/16 into 10.5.0.0 and 255.255.0.0. IPv4 only.
func cidrToDestMask(networkCIDR string) (dest, mask string, err error) {
	_, ipnet, err := net.ParseCIDR(networkCIDR)
	if err != nil {
		return "", "", werror.Wrap(err, "invalid CIDR %q", networkCIDR)
	}
	if len(ipnet.Mask) != 4 {
		return "", "", fmt.Errorf("only IPv4 CIDRs are supported, got %q", networkCIDR)
	}
	mask = fmt.Sprintf("%d.%d.%d.%d", ipnet.Mask[0], ipnet.Mask[1], ipnet.Mask[2], ipnet.Mask[3])
	return ipnet.IP.String(), mask, nil
}

// resolverAlreadyConfigured reports whether the first nameserver in a resolver file is desiredIP.
// Anything after it is ignored.
func resolverAlreadyConfigured(content, desiredIP string) bool {
	for _, line := range strings.FieldsFunc(content, func(r rune) bool { return r == '\n' }) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "nameserver ") {
			ip := strings.TrimSpace(strings.TrimPrefix(line, "nameserver "))
			return ip == desiredIP
		}
	}
	return false
}

// needsPrivilegeForResolver reports whether ConfigureDNS would need sudo. An unreadable file counts
// as yes.
func (n *BaseNetworkManager) needsPrivilegeForResolver(desiredIP string) bool {
	tld := n.configHandler.GetString("dns.domain")
	if tld == "" {
		return false
	}
	if err := validateDomain(tld); err != nil {
		return false
	}
	resolverFile := fmt.Sprintf("/etc/resolver/%s", tld)
	existingContent, err := n.shims.ReadFile(resolverFile)
	if err != nil {
		return true
	}
	return !resolverAlreadyConfigured(string(existingContent), desiredIP)
}

// needsPrivilegeForHostRoute reports whether ConfigureHostRoute would need sudo to add the live
// route. Returns false if the lookup fails, and leaves the error for ConfigureHostRoute to report.
func (n *BaseNetworkManager) needsPrivilegeForHostRoute(guestAddress string) bool {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" || guestAddress == "" {
		return false
	}
	inKernel, err := n.macOSRouteInKernel(networkCIDR, guestAddress)
	if err != nil {
		return false
	}
	return !inKernel
}
