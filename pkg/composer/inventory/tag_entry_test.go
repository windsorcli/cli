package inventory

import (
	"testing"

	"github.com/windsorcli/cli/pkg/composer/artifact"
)

// =============================================================================
// Test Helpers
// =============================================================================

func TestTagEntry(t *testing.T) {
	t.Run("KeepsTheDigestOfAChartTag", func(t *testing.T) {
		// Given a chart tag that pins a digest
		tag := artifact.ArtifactTag{
			Type: artifact.ArtifactTagChart, Name: "app", Repo: "oci://example.com/charts",
			Version: "1.0.0", Digest: "sha256:abc",
		}

		// When it becomes an entry
		entry := tagEntry("template", tag)

		// Then the entry has the digest
		if entry.Digest != "sha256:abc" {
			t.Errorf("expected the digest, got %+v", entry)
		}
	})
}
