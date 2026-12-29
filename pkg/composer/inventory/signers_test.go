package inventory_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestResult_CheckSigners(t *testing.T) {
	const (
		appImage  = "image: ghcr.io/example/worker:1.2.3 # artifact: type=image\n"
		coreImage = "image: quay.io/coreos/etcd:v3.7.2 # artifact: type=image\n"
	)
	// named returns the inventory of the project name with the source core, and the signer list that each has.
	named := func(t *testing.T, name, local, source string) *inventory.Result {
		t.Helper()
		m := setupMocks(t)
		project, core := t.TempDir(), t.TempDir()
		writeFile(t, project, "kustomize/app/values.yaml", appImage)
		writeFile(t, core, "kustomize/etcd/values.yaml", coreImage)
		if local != "" {
			writeFile(t, project, "contexts/_template/signers.yaml", "signers:\n"+local)
		}
		if source != "" {
			writeFile(t, core, "_template/signers.yaml", "signers:\n"+source)
		}
		m.runtime.ProjectRoot = project
		m.artifactBuilder.GetCacheDirFunc = func(registry, repository, tag string) (string, error) { return core, nil }
		result, err := inventory.NewLister(m.runtime, m.artifactBuilder).List(&blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: name},
			Sources:  []blueprintv1alpha1.Source{{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v0.9.0"}},
		}, inventory.Options{All: true})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		return result
	}
	list := func(t *testing.T, local, source string) *inventory.Result {
		t.Helper()
		return named(t, "app", local, source)
	}
	unsigned := func(prefix string) string { return "  - prefix: " + prefix + "\n    signed: false\n" }

	t.Run("CountsTheImagesThatTheListsCover", func(t *testing.T) {
		// Given a project that inherits the entry for etcd from core
		result := list(t, unsigned("ghcr.io/example/"), unsigned("quay.io/coreos/")+unsigned("quay.io/unused/"))

		// When checking the lists
		images, covered, err := result.CheckSigners()

		// Then both images have a rule, and the unused entry of core is not an error
		if err != nil || images != 2 || covered != 2 {
			t.Errorf("Expected 2 of 2 images and no error, got %d of %d and %v", covered, images, err)
		}
	})

	t.Run("AcceptsAnImageOfASourceThatNoListHas", func(t *testing.T) {
		// Given a source with no list
		result := list(t, unsigned("ghcr.io/example/"), "")

		// When checking the lists
		images, covered, err := result.CheckSigners()

		// Then only the local image has a rule
		if err != nil || images != 2 || covered != 1 {
			t.Errorf("Expected 1 of 2 images and no error, got %d of %d and %v", covered, images, err)
		}
	})

	t.Run("AcceptsASourceWithTheNameOfTheProject", func(t *testing.T) {
		// Given a project with the name of its source, and a source with no list
		result := named(t, "core", unsigned("ghcr.io/example/"), "")

		// When checking the lists
		images, covered, err := result.CheckSigners()

		// Then the image of the source is not a local image
		if err != nil || images != 2 || covered != 1 {
			t.Errorf("Expected 1 of 2 images and no error, got %d of %d and %v", covered, images, err)
		}
	})

	t.Run("FailsForTheLocalList", func(t *testing.T) {
		for name, test := range map[string]struct{ local, want string }{
			"NoList":      {"", "ghcr.io/example/worker: no prefix"},
			"UnusedEntry": {unsigned("ghcr.io/example/") + unsigned("ghcr.io/unused/"), "ghcr.io/unused/: no image"},
			"Malformed":   {"  - prefix: ghcr.io/example/\n", "set exactly one of"},
			"Duplicate":   {unsigned("ghcr.io/example/") + unsigned("ghcr.io/example/"), "ghcr.io/example/"},
			"Conflict": {unsigned("ghcr.io/example/") + "  - prefix: quay.io/coreos/etcd\n" +
				"    identity: someone@example.com\n    issuer: https://issuer.example.com\n",
				`the signer lists differ for image quay.io/coreos/etcd: blueprint "app"`},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a local list with a fault
				result := list(t, test.local, unsigned("quay.io/coreos/"))

				// When checking the lists
				_, _, err := result.CheckSigners()

				// Then the error has the fault
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Errorf("Expected %q, got %v", test.want, err)
				}
			})
		}
	})

	t.Run("FailsWhenASourceWasNotRead", func(t *testing.T) {
		// Given an inventory that lacks the source extra
		result := &inventory.Result{Unread: []string{"extra"}}

		// When checking the lists
		_, _, err := result.CheckSigners()

		// Then the error names the source
		if err == nil || !strings.Contains(err.Error(), "extra") {
			t.Errorf("Expected the source in the error, got %v", err)
		}
	})

	t.Run("ReadsTheListsOfTheProjectAndTheArtifact", func(t *testing.T) {
		// Given a project and a source with a list each
		result := list(t, unsigned("ghcr.io/example/"), unsigned("quay.io/coreos/"))

		// Then the project is first, and each path is the list of its blueprint
		if len(result.Signers) != 2 || result.Signers[0].Blueprint != "app" || result.Signers[1].Blueprint != "core" {
			t.Fatalf("Expected the lists of app and core, got %+v", result.Signers)
		}
		for _, file := range result.Signers {
			if _, err := os.Stat(file.Path); err != nil || filepath.Base(file.Path) != "signers.yaml" {
				t.Errorf("Expected a list at %s, got %v", file.Path, err)
			}
		}
	})
}
