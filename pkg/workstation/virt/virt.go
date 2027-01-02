// The Virt interface for the workstation's VM and container runtimes, plus the BaseVirt they embed.
// VirtualMachine and ContainerRuntime have the same method set, so the compiler can't tell them apart.

package virt

import (
	"context"
	"os"

	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Constants
// =============================================================================

// RETRY_WAIT is the backoff step in seconds while waiting for a VM address, zero when CI is "true".
var RETRY_WAIT = func() int {
	return map[bool]int{true: 0, false: 2}[os.Getenv("CI") == "true"]
}()

// =============================================================================
// Types
// =============================================================================

// VMInfo describes a running VM, with Disk and Memory in GB.
type VMInfo struct {
	Address string
	Arch    string
	CPUs    int
	Disk    int
	Memory  int
	Name    string
}

// BaseVirt holds the dependencies shared by the Virt implementations.
type BaseVirt struct {
	runtime       *runtime.Runtime
	shell         shell.Shell
	configHandler config.ConfigHandler
	projectRoot   string
	shims         *Shims
}

// =============================================================================
// Interfaces
// =============================================================================

// Virt is something that can be brought up, torn down, and configured: a VM or a container runtime.
type Virt interface {
	Up(ctx context.Context) error
	Down(ctx context.Context) error
	WriteConfig() error
}

// VirtualMachine is a Virt used in the VM role.
type VirtualMachine interface {
	Virt
}

// ContainerRuntime is a Virt used in the container runtime role.
type ContainerRuntime interface {
	Virt
}

// =============================================================================
// Constructor
// =============================================================================

// NewBaseVirt returns a BaseVirt wired to rt's shell, config handler, and project root. It panics if
// rt, the shell, or the config handler is nil.
func NewBaseVirt(rt *runtime.Runtime) *BaseVirt {
	if rt == nil {
		panic("runtime is required")
	}
	if rt.Shell == nil {
		panic("shell is required on runtime")
	}
	if rt.ConfigHandler == nil {
		panic("config handler is required on runtime")
	}

	return &BaseVirt{
		runtime:       rt,
		shell:         rt.Shell,
		configHandler: rt.ConfigHandler,
		projectRoot:   rt.ProjectRoot,
		shims:         NewShims(),
	}
}
