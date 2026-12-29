package artifact_test

import (
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/artifact"
)

// =============================================================================
// Fuzz Tests
// =============================================================================

// FuzzParseOCIReference checks that ParseOCIReference never panics and that every
// successful result is well formed. A normalized URL must parse back to the same name and tag.
func FuzzParseOCIReference(f *testing.F) {
	seeds := []string{
		"",
		"oci://ghcr.io/windsorcli/core:v1.0.0",
		"windsorcli/core:v1.0.0",
		"oci://ghcr.io/windsorcli/core@sha256:0123456789abcdef",
		"windsorcli/core@sha256:0123456789abcdef",
		"oci://localhost:5000/org/repo:v2",
		"core",
		"core:v1.0.0",
		"oci://ghcr.io/windsorcli/core",
		"oci://:",
		"/:",
		"a/b:",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		info, err := artifact.ParseOCIReference(input)
		if err != nil {
			if info != nil {
				t.Fatalf("got both a result and an error for %q", input)
			}
			return
		}
		if input == "" {
			if info != nil {
				t.Fatalf("expected nil result for empty input, got %+v", info)
			}
			return
		}
		if info == nil {
			t.Fatalf("got nil result and no error for %q", input)
		}
		if info.Name == "" || info.Tag == "" {
			t.Fatalf("empty name or tag for %q: %+v", input, info)
		}
		if strings.Contains(info.Name, "/") {
			t.Fatalf("name %q contains a slash for %q", info.Name, input)
		}
		if !strings.HasPrefix(info.URL, "oci://") {
			t.Fatalf("URL %q lacks the oci:// prefix for %q", info.URL, input)
		}
		if !strings.HasSuffix(input, info.Tag) {
			t.Fatalf("tag %q is not the end of %q", info.Tag, input)
		}

		again, err := artifact.ParseOCIReference(info.URL)
		if err != nil || again == nil {
			t.Fatalf("normalized URL %q does not parse: %v", info.URL, err)
		}
		if again.Name != info.Name || again.Tag != info.Tag || again.URL != info.URL {
			t.Fatalf("round trip changed %+v into %+v", info, again)
		}
	})
}
