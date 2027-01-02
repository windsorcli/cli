//go:build windows
// +build windows

// Windows host networking for clusters that run in a VM. Routes to the cluster network and resolves the
// cluster domain with an NRPT rule. There's no sudo, so changes need an elevated shell.

package network

import (
	"context"
	"fmt"
	"strings"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Constants
// =============================================================================

// The NRPT scripts take input from $env:WINDSOR_NRPT_* so config values never land in script text.

// nrptCheckScript prints the name servers of the first rule for the namespace, comma-joined, or nothing.
const nrptCheckScript = `
$r = Get-DnsClientNrptRule | Where-Object { $_.Namespace -eq $env:WINDSOR_NRPT_NAMESPACE } | Select-Object -First 1
if (-not $r) { '' } else { ($r.NameServers -join ',') }
`

// nrptAddOrUpdateScript sets or adds the namespace's rule, then clears the DNS cache.
const nrptAddOrUpdateScript = `
$namespace = $env:WINDSOR_NRPT_NAMESPACE
$dns = $env:WINDSOR_NRPT_DNS
$existingRule = Get-DnsClientNrptRule | Where-Object { $_.Namespace -eq $namespace }
if ($existingRule) {
  Set-DnsClientNrptRule -Namespace $namespace -NameServers $dns
} else {
  Add-DnsClientNrptRule -Namespace $namespace -NameServers $dns -DisplayName ("Local DNS for " + $env:WINDSOR_NRPT_DOMAIN)
}
if ($?) {
  Clear-DnsClientCache
}
`

// nrptRevertScript removes the namespace's rule and stays quiet if there isn't one.
const nrptRevertScript = `
Remove-DnsClientNrptRule -Namespace $env:WINDSOR_NRPT_NAMESPACE -Force -ErrorAction SilentlyContinue
`

// nrptEffectiveFirstNameServerScript prints the first name server in effect after Group Policy is merged.
const nrptEffectiveFirstNameServerScript = `
$rule = Get-DnsClientNrptPolicy -Effective -ErrorAction SilentlyContinue | Where-Object { $_.Namespace -eq $env:WINDSOR_NRPT_NAMESPACE } | Select-Object -First 1
if ($rule) {
  $servers = $rule.NameServers -join ','
  ($servers.Split(',') | Select-Object -First 1).Trim()
}
`

// =============================================================================
// Public Methods
// =============================================================================

// ConfigureHostRoute adds a route to the cluster network via the VM, unless one already exists. There's no
// sudo here, so it only works from an elevated shell, and the warning is all it does about that.
func (n *BaseNetworkManager) ConfigureHostRoute(ctx context.Context) error {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" {
		networkCIDR = constants.DefaultNetworkCIDR
	}
	cidr, err := validateCIDR(networkCIDR)
	if err != nil {
		return err
	}
	guestIP := n.configHandler.GetString("workstation.address")
	if guestIP == "" {
		return fmt.Errorf("guest address is required")
	}
	guest, err := validateIPAddress(guestIP)
	if err != nil {
		return werror.Wrap(err, "invalid workstation.address")
	}

	output, err := n.shell.ExecSilent(
		"powershell",
		"-Command",
		fmt.Sprintf("Get-NetRoute -DestinationPrefix %s -ErrorAction SilentlyContinue | Where-Object { $_.NextHop -eq '%s' }", cidr, guest),
	)
	if err != nil {
		return werror.Wrap(err, "failed to check if route exists")
	}

	if strings.TrimSpace(output) != "" {
		return nil
	}

	return presenter.Track(ctx, "network:route", "Configuring host route", func(ctx context.Context) error {
		presenter.Warn(ctx, "This step requires elevated privileges.")
		output, err := n.shell.ExecSilent(
			"powershell",
			"-Command",
			fmt.Sprintf("New-NetRoute -DestinationPrefix %s -NextHop %s -RouteMetric 1", cidr, guest),
		)
		if err != nil {
			return werror.Wrap(err, "failed to add route, output: %s", output)
		}
		return nil
	})
}

// ConfigureDNS adds or updates an NRPT rule that sends dns.domain lookups to the cluster DNS server. It
// leaves the rule alone if its first name server already matches, and warns if Group Policy overrides it.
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
	dns, err := validateIPAddress(dnsIP)
	if err != nil {
		return werror.Wrap(err, "invalid DNS resolver address")
	}

	namespace := "." + domain
	nrptEnv := map[string]string{
		"WINDSOR_NRPT_NAMESPACE": namespace,
		"WINDSOR_NRPT_DNS":       dns,
		"WINDSOR_NRPT_DOMAIN":    domain,
	}

	output, err := n.shell.ExecSilentWithEnv(
		"powershell",
		nrptEnv,
		"-Command",
		nrptCheckScript,
	)
	if err != nil {
		return werror.Wrap(err, "failed to check existing DNS rules for %s", domain)
	}

	currentIP := strings.TrimSpace(output)
	if idx := strings.Index(currentIP, ","); idx > 0 {
		currentIP = strings.TrimSpace(currentIP[:idx])
	}

	if currentIP != dns {
		n.dnsChanged = true
		if err := presenter.Track(ctx, "network:dns", fmt.Sprintf("Configuring DNS for '*.%s'", domain), func(ctx context.Context) error {
			presenter.Warn(ctx, "This step requires elevated privileges.")
			if _, err := n.shell.ExecProgressWithEnv(fmt.Sprintf("Configuring DNS for '*.%s'", domain), "powershell", nrptEnv, "-Command", nrptAddOrUpdateScript); err != nil {
				return werror.Wrap(err, "failed to add or update DNS rule for %s", domain)
			}
			return nil
		}); err != nil {
			return err
		}
	}

	if msg := n.gpoOverridesNrptRuleWarning(nrptEnv, dns); msg != "" {
		presenter.Warn(ctx, msg)
	}

	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// RevertHostRoute removes every route to the cluster CIDR, whatever the next hop, and ignores a missing
// one. Note that it's a no-op if network.cidr_block is unset, unlike ConfigureHostRoute.
func (n *BaseNetworkManager) RevertHostRoute() error {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" {
		return nil
	}
	cidr, err := validateCIDR(networkCIDR)
	if err != nil {
		return err
	}
	script := fmt.Sprintf("Remove-NetRoute -DestinationPrefix %s -Confirm:$false -ErrorAction SilentlyContinue", cidr)
	if _, err := n.shell.ExecSilent("powershell", "-Command", script); err != nil {
		return werror.Wrap(err, "failed to remove host route")
	}
	return nil
}

// RevertDNS removes the NRPT rule for dns.domain. A missing rule isn't an error, and an unset domain is a
// no-op.
func (n *BaseNetworkManager) RevertDNS() error {
	domain := n.configHandler.GetString("dns.domain")
	if domain == "" {
		return nil
	}
	if err := validateDomain(domain); err != nil {
		return err
	}
	env := map[string]string{"WINDSOR_NRPT_NAMESPACE": "." + domain}
	if _, err := n.shell.ExecSilentWithEnv("powershell", env, "-Command", nrptRevertScript); err != nil {
		return werror.Wrap(err, "failed to remove DNS rule")
	}
	return nil
}

// FlushDNS clears the Windows DNS client cache.
func (n *BaseNetworkManager) FlushDNS(ctx context.Context) error {
	if _, err := n.shell.ExecSilent("powershell", "-Command", "Clear-DnsClientCache"); err != nil {
		return werror.Wrap(err, "Error flushing DNS cache")
	}
	return nil
}

// needsPrivilegeForResolver reports whether the NRPT rule for dns.domain is missing or has another first
// name server. It's false if the domain is unset or invalid, or the check fails.
func (n *BaseNetworkManager) needsPrivilegeForResolver(desiredIP string) bool {
	domain := n.configHandler.GetString("dns.domain")
	if domain == "" {
		return false
	}
	if err := validateDomain(domain); err != nil {
		return false
	}
	env := map[string]string{"WINDSOR_NRPT_NAMESPACE": "." + domain}
	output, err := n.shell.ExecSilentWithEnv("powershell", env, "-Command", nrptCheckScript)
	if err != nil {
		return false
	}
	currentIP := strings.TrimSpace(output)
	if currentIP == "" {
		return true
	}
	if idx := strings.Index(currentIP, ","); idx > 0 {
		currentIP = strings.TrimSpace(currentIP[:idx])
	}
	return currentIP != desiredIP
}

// gpoOverridesNrptRuleWarning returns a warning if the effective NRPT policy names a different server than
// desiredIP, which usually means Group Policy. No effective rule or a failed query returns "".
func (n *BaseNetworkManager) gpoOverridesNrptRuleWarning(env map[string]string, desiredIP string) string {
	output, err := n.shell.ExecSilentWithEnv("powershell", env, "-Command", nrptEffectiveFirstNameServerScript)
	if err != nil {
		return ""
	}
	effectiveIP := strings.TrimSpace(output)
	if effectiveIP == "" || effectiveIP == desiredIP {
		return ""
	}
	return fmt.Sprintf("\n⚠ NRPT rule for *.%s was added locally, but the effective rule resolves to a different name server (%s). This usually means a Group Policy is overriding the local rule. Contact your IT administrator to permit per-machine NRPT for *.%s.", env["WINDSOR_NRPT_DOMAIN"], effectiveIP, env["WINDSOR_NRPT_DOMAIN"])
}

// needsPrivilegeForHostRoute reports whether the route via guestAddress is missing. It's false if the CIDR
// or address is unset or invalid, or the check fails.
func (n *BaseNetworkManager) needsPrivilegeForHostRoute(guestAddress string) bool {
	networkCIDR := n.configHandler.GetString("network.cidr_block")
	if networkCIDR == "" || guestAddress == "" {
		return false
	}
	cidr, err := validateCIDR(networkCIDR)
	if err != nil {
		return false
	}
	guest, err := validateIPAddress(guestAddress)
	if err != nil {
		return false
	}
	output, err := n.shell.ExecSilent(
		"powershell",
		"-Command",
		fmt.Sprintf("Get-NetRoute -DestinationPrefix %s -ErrorAction SilentlyContinue | Where-Object { $_.NextHop -eq '%s' }", cidr, guest),
	)
	if err != nil {
		return false
	}
	return strings.TrimSpace(output) == ""
}
