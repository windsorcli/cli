//go:build integration
// +build integration

package integration

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/integration/helpers"
	"github.com/windsorcli/cli/pkg/composer/artifact"
)

// =============================================================================
// Integration Tests
// =============================================================================

func TestPush_PublishesTheUpgradeRange(t *testing.T) {
	t.Parallel()

	// Given a project that declares the versions that can upgrade
	reg := startClientRegistry(t, anonymousAccess, false)
	dir, env := prepareRegistryProject(t, reg.host, "")
	writeProjectFile(t, dir, "contexts/_template/metadata.yaml", "name: client\nupgrade:\n  from: \">=0.10.4\"\n")

	// When the artifact is pushed
	_, stderr, err := helpers.RunCLI(dir, []string{"push", reg.host + "/example/client:v0.11.0"}, env)
	if err != nil {
		t.Fatalf("push failed: %v: %s", err, stderr)
	}

	// Then the manifest has the annotation and metadata.yaml has the block
	ref, err := name.ParseReference(reg.host + "/example/client:v0.11.0")
	if err != nil {
		t.Fatal(err)
	}
	img, err := remote.Image(ref)
	if err != nil {
		t.Fatalf("cannot read the pushed artifact: %v", err)
	}
	manifest, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if got := manifest.Annotations[artifact.UpgradeFromAnnotationKey]; got != ">=0.10.4" {
		t.Errorf("expected the upgrade-from annotation, got %q", got)
	}
	layers, err := img.Layers()
	if err != nil || len(layers) != 1 {
		t.Fatalf("expected one layer, got %v", err)
	}
	blob, err := layers[0].Compressed()
	if err != nil {
		t.Fatal(err)
	}
	defer blob.Close()
	content, err := io.ReadAll(blob)
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "pushed.tar.gz")
	if err := os.WriteFile(bundle, content, 0o600); err != nil {
		t.Fatal(err)
	}
	var meta artifact.BlueprintMetadataInput
	if err := yaml.Unmarshal(readBundleEntries(t, bundle)["metadata.yaml"], &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Upgrade == nil || meta.Upgrade.From != ">=0.10.4" {
		t.Errorf("expected the upgrade block, got %+v", meta.Upgrade)
	}
}
