//go:build !windows

package airgap_test

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/airgap"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestInspect_SpecialFile(t *testing.T) {
	for _, name := range []string{"extra", "bundle.json", airgap.SignatureName} {
		t.Run(name, func(t *testing.T) {
			// Given a bundle with a named pipe, which blocks a program that opens it
			s := newSignedSite(t)
			s.mustBuild(t)
			target := filepath.Join(s.options.Output, name)
			if name != "extra" {
				removeFile(t, target)
			}
			if err := syscall.Mkfifo(target, 0o644); err != nil {
				t.Fatal(err)
			}

			// When inspecting it
			_, err := airgap.Inspect(context.Background(), s.options.Output, airgap.InspectOptions{})

			// Then the error names the file
			expectError(t, err, name+" is a special file")
		})
	}
}
