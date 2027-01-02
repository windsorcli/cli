// OS and library calls the virt package makes, behind function fields so tests can fake the host.
// Note that not every call goes through here: sleeps, clocks, and some JSON decoding are direct.

package virt

import (
	"io"
	"runtime"

	"github.com/goccy/go-yaml"
	"github.com/shirou/gopsutil/mem"
	"github.com/windsorcli/cli/internal/shims"
)

// =============================================================================
// Interfaces
// =============================================================================

// YAMLEncoder is the part of yaml.Encoder that virt uses.
type YAMLEncoder interface {
	Encode(v any) error
	Close() error
}

// =============================================================================
// Types
// =============================================================================

// Shims adds host and YAML encoder calls to the shared shims.Shims.
type Shims struct {
	shims.Shims
	GOARCH         func() string
	NumCPU         func() int
	VirtualMemory  func() (*mem.VirtualMemoryStat, error)
	NewYAMLEncoder func(w io.Writer, opts ...yaml.EncodeOption) YAMLEncoder
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns Shims backed by the real host and libraries.
func NewShims() *Shims {
	return &Shims{
		Shims:         *shims.NewShims(),
		GOARCH:        func() string { return runtime.GOARCH },
		NumCPU:        func() int { return runtime.NumCPU() },
		VirtualMemory: mem.VirtualMemory,
		NewYAMLEncoder: func(w io.Writer, opts ...yaml.EncodeOption) YAMLEncoder {
			return yaml.NewEncoder(w, opts...)
		},
	}
}
