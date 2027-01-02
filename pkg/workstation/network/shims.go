// System call seams for the network package, so tests can fake files, temp dirs and network interfaces.

package network

import (
	"net"
	"os"

	"github.com/windsorcli/cli/internal/shims"
)

// =============================================================================
// Interfaces
// =============================================================================

// NetworkInterfaceProvider lists network interfaces and their addresses.
type NetworkInterfaceProvider interface {
	Interfaces() ([]net.Interface, error)
	InterfaceAddrs(iface net.Interface) ([]net.Addr, error)
}

// =============================================================================
// Types
// =============================================================================

// Shims is the shared shims plus the ones only this package needs.
type Shims struct {
	shims.Shims
	ReadLink  func(string) (string, error)
	MkdirTemp func(dir, pattern string) (string, error)
}

// RealNetworkInterfaceProvider reads interfaces from the host.
type RealNetworkInterfaceProvider struct{}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns Shims wired to the real system calls.
func NewShims() *Shims {
	return &Shims{
		Shims:     *shims.NewShims(),
		ReadLink:  os.Readlink,
		MkdirTemp: os.MkdirTemp,
	}
}

// NewNetworkInterfaceProvider returns a provider that reads the host's real network interfaces.
func NewNetworkInterfaceProvider() NetworkInterfaceProvider {
	return &RealNetworkInterfaceProvider{}
}

// =============================================================================
// Public Methods
// =============================================================================

// Interfaces returns the host's network interfaces, including ones that are down.
func (p *RealNetworkInterfaceProvider) Interfaces() ([]net.Interface, error) {
	return net.Interfaces()
}

// InterfaceAddrs returns the addresses assigned to iface.
func (p *RealNetworkInterfaceProvider) InterfaceAddrs(iface net.Interface) ([]net.Addr, error) {
	return iface.Addrs()
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time check that RealNetworkInterfaceProvider implements NetworkInterfaceProvider.
var _ NetworkInterfaceProvider = (*RealNetworkInterfaceProvider)(nil)
