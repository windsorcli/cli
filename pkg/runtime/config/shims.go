// System calls the config package makes, held in a struct so tests can replace them.

package config

import (
	"crypto/rand"
	"path/filepath"

	"github.com/goccy/go-yaml"

	"github.com/windsorcli/cli/internal/shims"
)

// =============================================================================
// Types
// =============================================================================

// Shims is the shared shims plus a strict YAML decoder, symlink resolution and a random source.
type Shims struct {
	shims.Shims
	YamlUnmarshalStrict func(data []byte, v any) error
	EvalSymlinks        func(path string) (string, error)
	CryptoRandRead      func([]byte) (int, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns Shims backed by the real implementations.
func NewShims() *Shims {
	return &Shims{
		Shims: *shims.NewShims(),
		YamlUnmarshalStrict: func(data []byte, v any) error {
			return yaml.UnmarshalWithOptions(data, v, yaml.Strict())
		},
		EvalSymlinks:   filepath.EvalSymlinks,
		CryptoRandRead: rand.Read,
	}
}
