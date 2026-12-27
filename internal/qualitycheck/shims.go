// The Shims hold the system calls of qualitycheck.
// It provides NewShims for the real calls, and a test replaces single fields.

package main

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/windsorcli/cli/internal/werror"
	"golang.org/x/tools/go/packages"
)

// =============================================================================
// Types
// =============================================================================

// Shims holds the functions that read files and run Go tools.
type Shims struct {
	ReadFile     func(name string) ([]byte, error)
	WriteFile    func(name string, data []byte, perm fs.FileMode) error
	WalkDir      func(root string, fn fs.WalkDirFunc) error
	MkdirTemp    func(dir, pattern string) (string, error)
	RemoveAll    func(path string) error
	LoadPackages func(cfg *packages.Config, patterns ...string) ([]*packages.Package, error)
	RunGo        func(dir string, args ...string) ([]byte, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewShims returns the Shims that call the real system.
func NewShims() *Shims {
	return &Shims{
		ReadFile:     os.ReadFile,
		WriteFile:    os.WriteFile,
		WalkDir:      filepath.WalkDir,
		MkdirTemp:    os.MkdirTemp,
		RemoveAll:    os.RemoveAll,
		LoadPackages: packages.Load,
		RunGo:        runGo,
	}
}

// =============================================================================
// Helpers
// =============================================================================

// runGo runs the go command in dir and returns its standard output.
// The error holds the standard error text, so a progress line never mixes with the output.
func runGo(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...) // #nosec G204 -- qualitycheck builds each argument.
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return output, werror.Errorf("%w\n%s", err, stderr.String())
	}
	return output, nil
}
