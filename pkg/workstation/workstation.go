// Brings a context's workstation up and down: VM, container runtime and host networking. Services like
// DNS and registries come from Terraform, so when the blueprint has a workstation component, host
// networking waits until it's applied. Nothing here should surprise an operator with a sudo prompt
// during an apply.

package workstation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	"github.com/windsorcli/cli/pkg/workstation/network"
	"github.com/windsorcli/cli/pkg/workstation/virt"
)

// =============================================================================
// Types
// =============================================================================

// Workstation runs the VM, container runtime and host networking of a context.
type Workstation struct {
	configHandler config.ConfigHandler
	shell         shell.Shell
	evaluator     evaluator.ExpressionEvaluator
	runtime       *runtime.Runtime
	shims         *shims.Shims

	NetworkManager   network.NetworkManager
	VirtualMachine   virt.VirtualMachine
	ContainerRuntime virt.ContainerRuntime

	// DeferHostGuestSetup postpones host networking until the workstation component is applied.
	DeferHostGuestSetup bool

	deferredWork []DeferredWorkItem
}

// DeferredWorkItem is a skipped elevated step, where Required means the apply stopped on it.
type DeferredWorkItem struct {
	Required bool
	Outcome  string
	Command  string
}

// NetworkChange is one host change, with Kind "host-route", "vm-forward" or "dns-resolver".
type NetworkChange struct {
	Kind   string
	Detail string
}

// =============================================================================
// Constructor
// =============================================================================

// NewWorkstation returns a Workstation for rt, taking any components set in opts[0]. Prepare creates
// the rest. It panics if rt or its config handler, shell or evaluator is nil.
func NewWorkstation(rt *runtime.Runtime, opts ...*Workstation) *Workstation {
	if rt == nil {
		panic("runtime is required")
	}
	if rt.ConfigHandler == nil {
		panic("config handler is required on runtime")
	}
	if rt.Shell == nil {
		panic("shell is required on runtime")
	}
	if rt.Evaluator == nil {
		panic("evaluator is required on runtime")
	}

	workstation := &Workstation{
		configHandler: rt.ConfigHandler,
		shell:         rt.Shell,
		evaluator:     rt.Evaluator,
		runtime:       rt,
		shims:         shims.NewShims(),
	}

	if len(opts) > 0 && opts[0] != nil {
		overrides := opts[0]
		if overrides.NetworkManager != nil {
			workstation.NetworkManager = overrides.NetworkManager
		}
		if overrides.VirtualMachine != nil {
			workstation.VirtualMachine = overrides.VirtualMachine
		}
		if overrides.ContainerRuntime != nil {
			workstation.ContainerRuntime = overrides.ContainerRuntime
		}
	}

	return workstation
}

// =============================================================================
// Public Methods
// =============================================================================

// Prepare creates the components the context needs that aren't set yet. Load config first. Note that
// on platform incus, a new IncusVirt also replaces VirtualMachine.
func (w *Workstation) Prepare() error {
	workstationRuntime := w.configHandler.GetString("workstation.runtime")

	if w.NetworkManager == nil {
		if workstationRuntime == "colima" {
			networkInterfaceProvider := network.NewNetworkInterfaceProvider()
			w.NetworkManager = network.NewColimaNetworkManager(w.runtime, networkInterfaceProvider)
		} else {
			w.NetworkManager = network.NewBaseNetworkManager(w.runtime)
		}
	}

	if workstationRuntime == "colima" && w.VirtualMachine == nil {
		w.VirtualMachine = virt.NewColimaVirt(w.runtime)
	}

	platform := w.configHandler.GetString("platform")
	if platform == "incus" {
		if w.ContainerRuntime == nil {
			w.ContainerRuntime = virt.NewIncusVirt(w.runtime)
			if incusVirt, ok := w.ContainerRuntime.(*virt.IncusVirt); ok {
				w.VirtualMachine = incusVirt.ColimaVirt
			}
		}
	} else if platform == "docker" && w.ContainerRuntime == nil {
		w.ContainerRuntime = virt.NewDockerVirt(w.runtime)
	}

	return nil
}

// AnnotateApplyError lets the container runtime add a recovery hint to err. Otherwise err comes back
// unchanged.
func (w *Workstation) AnnotateApplyError(err error) error {
	if a, ok := w.ContainerRuntime.(interface{ AnnotateApplyError(error) error }); ok {
		return a.AnnotateApplyError(err)
	}
	return err
}

// Up starts the VM and container runtime, then configures host networking unless DeferHostGuestSetup
// is set. Colima with incus still gets its guest configured when deferred. Call Prepare first.
func (w *Workstation) Up(ctx context.Context) error {
	w.deferredWork = nil
	if err := w.shims.Setenv("NO_CACHE", "true"); err != nil {
		return werror.Wrap(err, "Error setting NO_CACHE environment variable")
	}

	workstationRuntime := w.configHandler.GetString("workstation.runtime")
	if workstationRuntime == "colima" && w.VirtualMachine != nil {
		if err := w.VirtualMachine.WriteConfig(); err != nil {
			return werror.Wrap(err, "error writing virtual machine config")
		}
		if err := w.VirtualMachine.Up(ctx); err != nil {
			return werror.Wrap(err, "error running virtual machine Up command")
		}
		if err := w.WriteState(); err != nil {
			return werror.Wrap(err, "error writing workstation state")
		}
		if w.NetworkManager != nil && w.configHandler.GetString("platform") == "incus" {
			if err := w.NetworkManager.ConfigureGuest(); err != nil {
				return werror.Wrap(err, "error configuring guest SSH")
			}
		}
	}

	if w.ContainerRuntime != nil {
		if err := w.ContainerRuntime.WriteConfig(); err != nil {
			return werror.Wrap(err, "failed to write container runtime config")
		}
		if err := w.ContainerRuntime.Up(ctx); err != nil {
			return werror.Wrap(err, "error running container runtime Up command")
		}
	}

	if w.NetworkManager != nil && !w.DeferHostGuestSetup {
		if workstationRuntime == "colima" {
			if err := w.NetworkManager.ConfigureGuest(); err != nil {
				return werror.Wrap(err, "error configuring guest")
			}
			if err := w.NetworkManager.ConfigureHostRoute(ctx); err != nil {
				return werror.Wrap(err, "error configuring host route")
			}
		}
		dnsDomain := w.configHandler.GetString("dns.domain")
		if dnsDomain != "" && w.configHandler.GetString("workstation.dns.address") != "" {
			if err := w.NetworkManager.ConfigureDNS(ctx); err != nil {
				return werror.Wrap(err, "error configuring DNS")
			}
			if w.NetworkManager.DNSChanged() {
				if err := w.FlushDNS(ctx); err != nil {
					return werror.Wrap(err, "error flushing DNS cache")
				}
			}
		}
	}

	return nil
}

// PrepareForUp sets DeferHostGuestSetup when Terraform is enabled and the blueprint has a
// "workstation" component. Call it before Up.
func (w *Workstation) PrepareForUp(blueprint *blueprintv1alpha1.Blueprint) {
	w.DeferHostGuestSetup = false
	if blueprint == nil || !w.configHandler.GetBool("terraform.enabled", false) {
		return
	}
	for _, c := range blueprint.TerraformComponents {
		if c.GetID() == "workstation" {
			w.DeferHostGuestSetup = true
			break
		}
	}
}

// ConfigureNetwork sets up the guest and host route (colima only) and then DNS, if a domain and
// address are set. A dnsAddressOverride is set in config first. It doesn't flush the DNS cache.
func (w *Workstation) ConfigureNetwork(ctx context.Context, dnsAddressOverride string, showStatus bool) error {
	if w.NetworkManager == nil {
		return nil
	}
	if dnsAddressOverride != "" {
		_ = w.configHandler.Set("workstation.dns.address", dnsAddressOverride)
	}
	workstationRuntime := w.configHandler.GetString("workstation.runtime")
	if workstationRuntime == "colima" {
		if err := w.NetworkManager.ConfigureGuest(); err != nil {
			return werror.Wrap(err, "error configuring guest")
		}
		if err := w.NetworkManager.ConfigureHostRoute(ctx); err != nil {
			return werror.Wrap(err, "error configuring host route")
		}
		if showStatus {
			presenter.Message(ctx, "network: ready")
		}
	} else if showStatus {
		presenter.Message(ctx, "network: skipped (not colima)")
	}
	dnsDomain := w.configHandler.GetString("dns.domain")
	if dnsDomain != "" && w.configHandler.GetString("workstation.dns.address") != "" {
		if err := w.NetworkManager.ConfigureDNS(ctx); err != nil {
			return werror.Wrap(err, "error configuring DNS")
		}
		if showStatus {
			presenter.Message(ctx, fmt.Sprintf("dns: %s @ %s", w.configHandler.GetString("dns.domain"), w.configHandler.GetString("workstation.dns.address")))
		}
	} else if showStatus {
		presenter.Message(ctx, "dns: skipped (domain or address not set)")
	}
	return nil
}

// RevertNetwork removes the guest forwarding and host route (colima only) and the DNS resolver entry.
// It's meant to be safe on a partial setup, but may still run sudo.
func (w *Workstation) RevertNetwork(ctx context.Context, showStatus bool) error {
	if w.NetworkManager == nil {
		return nil
	}
	workstationRuntime := w.configHandler.GetString("workstation.runtime")
	if workstationRuntime == "colima" {
		if err := w.NetworkManager.RevertGuest(); err != nil {
			return werror.Wrap(err, "error reverting guest")
		}
		if err := w.NetworkManager.RevertHostRoute(); err != nil {
			return werror.Wrap(err, "error reverting host route")
		}
		if showStatus {
			presenter.Message(ctx, "network: reverted")
		}
	} else if showStatus {
		presenter.Message(ctx, "network: skipped (not colima)")
	}
	if err := w.NetworkManager.RevertDNS(); err != nil {
		return werror.Wrap(err, "error reverting DNS")
	}
	if showStatus {
		presenter.Message(ctx, "dns: reverted")
	}
	return nil
}

// MakeApplyHook returns the apply callback, or nil unless setup is deferred. After the workstation
// component it saves the DNS address and state, and records missing host setup as deferred work. It
// halts only if the cluster route is missing.
func (w *Workstation) MakeApplyHook() func(ctx context.Context, componentID string) (bool, error) {
	if !w.DeferHostGuestSetup {
		return nil
	}
	return func(ctx context.Context, componentID string) (bool, error) {
		if componentID != "workstation" {
			return false, nil
		}
		dnsAddr := ""
		if w.runtime.TerraformProvider != nil {
			outputs, err := w.runtime.TerraformProvider.GetTerraformOutputs("workstation")
			if err != nil {
				return false, werror.Wrap(err, "error reading workstation terraform outputs")
			}
			for _, key := range []string{"dns_ip", "dns_address"} {
				if v, ok := outputs[key]; ok && v != nil {
					s := fmt.Sprint(v)
					if s != "" {
						dnsAddr = s
						break
					}
				}
			}
		}
		if dnsAddr != "" {
			if err := w.configHandler.Set("workstation.dns.address", dnsAddr); err != nil {
				return false, werror.Wrap(err, "error persisting workstation.dns.address from terraform output")
			}
		}
		if err := w.WriteState(); err != nil {
			return false, werror.Wrap(err, "error writing workstation state")
		}
		if w.NetworkManager == nil {
			return false, nil
		}
		halt := false
		if w.NetworkManager.NeedsPrivilegeForCluster() {
			w.appendDeferredWork(DeferredWorkItem{
				Required: true,
				Command:  "windsor configure network",
			})
			halt = true
		}
		if w.NetworkManager.NeedsPrivilegeForDNS() {
			domain := w.configHandler.GetString("dns.domain")
			w.appendDeferredWork(DeferredWorkItem{
				Command: "windsor configure network",
				Outcome: fmt.Sprintf("use *.%s in your browser", domain),
			})
		}
		return halt, nil
	}
}

// RestoreClusterRoute re-adds a missing cluster route when Terraform state lives in Kubernetes and
// setup is deferred. It returns false, and records deferred work, if that would need a prompt. A guest
// with no network yet counts as fine.
func (w *Workstation) RestoreClusterRoute(ctx context.Context) (bool, error) {
	if !w.DeferHostGuestSetup || w.NetworkManager == nil {
		return true, nil
	}
	if w.configHandler.GetTerraformBackendType() != "kubernetes" {
		return true, nil
	}
	if !w.NetworkManager.NeedsPrivilegeForCluster() || !w.NetworkManager.GuestNetworkReady() {
		return true, nil
	}
	if !canElevateNonInteractively(w.shell) {
		w.appendDeferredWork(DeferredWorkItem{
			Required: true,
			Command:  "windsor configure network",
		})
		return false, nil
	}
	if err := w.NetworkManager.ConfigureGuest(); err != nil {
		return false, werror.Wrap(err, "error configuring guest")
	}
	if err := w.NetworkManager.ConfigureHostRoute(ctx); err != nil {
		return false, werror.Wrap(err, "error configuring host route")
	}
	return true, nil
}

// FlushDNS flushes the DNS cache. It's a no-op without a network manager, DNS domain and DNS address.
func (w *Workstation) FlushDNS(ctx context.Context) error {
	if w.NetworkManager == nil {
		return nil
	}
	dnsDomain := w.configHandler.GetString("dns.domain")
	dnsAddress := w.configHandler.GetString("workstation.dns.address")
	if dnsDomain != "" && dnsAddress != "" {
		return w.NetworkManager.FlushDNS(ctx)
	}
	return nil
}

// MakePostApplyHook returns the post-apply callback, or nil unless setup is deferred. It flushes DNS
// after the workstation component, but only if DNS was changed during this run.
func (w *Workstation) MakePostApplyHook() func(ctx context.Context, componentID string) error {
	if !w.DeferHostGuestSetup {
		return nil
	}
	return func(ctx context.Context, componentID string) error {
		if componentID != "workstation" {
			return nil
		}
		if w.NetworkManager == nil || !w.NetworkManager.DNSChanged() {
			return nil
		}
		return w.FlushDNS(ctx)
	}
}

// Down reverts host networking, then stops the container runtime and VM. The revert goes first because
// it needs the VM. It only warns if the revert fails, and defers it if it'd need a prompt.
func (w *Workstation) Down(ctx context.Context) error {
	w.deferredWork = nil
	if w.NetworkManager != nil && (w.NetworkManager.IsHostRouteInstalled() || w.NetworkManager.IsResolverInstalled()) {
		if canElevateNonInteractively(w.shell) {
			if err := w.RevertNetwork(ctx, true); err != nil {
				presenter.Warn(ctx, fmt.Sprintf("failed to revert host network configuration: %v", err))
			}
		} else {
			w.appendDeferredWork(DeferredWorkItem{
				Command: "windsor configure network --revert",
				Outcome: "remove host configuration",
			})
		}
	}

	platform := w.configHandler.GetString("platform")

	if w.ContainerRuntime != nil {
		if err := w.ContainerRuntime.Down(ctx); err != nil {
			return werror.Wrap(err, "Error running container runtime Down command")
		}
	}

	if w.VirtualMachine != nil && platform != "incus" {
		if err := w.VirtualMachine.Down(ctx); err != nil {
			return werror.Wrap(err, "Error running virtual machine Down command")
		}
	}

	return nil
}

// WriteState saves the config's workstation keys to the context's workstation.yaml. With no such keys,
// the file is removed.
func (w *Workstation) WriteState() error {
	return w.configHandler.SaveWorkstationState()
}

// IsProvisioned reports whether the context has a workstation.yaml. That only means state was written,
// not that Terraform applied. A missing file isn't an error.
func (w *Workstation) IsProvisioned() (bool, error) {
	projectRoot, err := w.shell.GetProjectRoot()
	if err != nil {
		return false, werror.Wrap(err, "error resolving project root")
	}
	statePath := filepath.Join(projectRoot, ".windsor", "contexts", w.configHandler.GetContext(), "workstation.yaml")
	if _, err := w.shims.Stat(statePath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, werror.Wrap(err, "error checking workstation state")
	}
	return true, nil
}

// DeferredWork returns the steps skipped since the last Up or Down, which both reset the list.
func (w *Workstation) DeferredWork() []DeferredWorkItem {
	return w.deferredWork
}

// PendingNetworkChanges lists what 'windsor configure network' would change, or nil if nothing is
// pending or there's no network manager.
func (w *Workstation) PendingNetworkChanges() []NetworkChange {
	if w.NetworkManager == nil {
		return nil
	}
	var changes []NetworkChange
	if w.NetworkManager.NeedsPrivilegeForCluster() {
		changes = append(changes, w.clusterNetworkChanges()...)
	}
	if w.NetworkManager.NeedsPrivilegeForDNS() {
		changes = append(changes, w.resolverNetworkChange())
	}
	return changes
}

// PendingNetworkReverts lists what 'windsor configure network --revert' would remove. The VM
// forwarding isn't probed, it's listed whenever the host route is there.
func (w *Workstation) PendingNetworkReverts() []NetworkChange {
	if w.NetworkManager == nil {
		return nil
	}
	var changes []NetworkChange
	if w.NetworkManager.IsHostRouteInstalled() {
		changes = append(changes, w.clusterNetworkChanges()...)
	}
	if w.NetworkManager.IsResolverInstalled() {
		changes = append(changes, w.resolverNetworkChange())
	}
	return changes
}

// =============================================================================
// Private Methods
// =============================================================================

// appendDeferredWork adds item to the list. It doesn't dedupe.
func (w *Workstation) appendDeferredWork(item DeferredWorkItem) {
	w.deferredWork = append(w.deferredWork, item)
}

// clusterNetworkChanges describes the host route and VM forwarding, using the default CIDR if none is
// set. The forwarding text is fixed and always names the docker bridge.
func (w *Workstation) clusterNetworkChanges() []NetworkChange {
	cidr := w.configHandler.GetString("network.cidr_block")
	if cidr == "" {
		cidr = constants.DefaultNetworkCIDR
	}
	gateway := w.configHandler.GetString("workstation.address")
	return []NetworkChange{
		{Kind: "host-route", Detail: fmt.Sprintf("%s via %s", cidr, gateway)},
		{Kind: "vm-forward", Detail: "col0 -> docker bridge"},
	}
}

// resolverNetworkChange describes the resolver entry for the configured domain and DNS address.
func (w *Workstation) resolverNetworkChange() NetworkChange {
	domain := w.configHandler.GetString("dns.domain")
	address := w.configHandler.GetString("workstation.dns.address")
	return NetworkChange{Kind: "dns-resolver", Detail: fmt.Sprintf("*.%s -> %s", domain, address)}
}
