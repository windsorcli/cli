package inventory_test

import (
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

func testInventory() inventory.Inventory {
	return inventory.Inventory{Artifacts: []inventory.Entry{
		{Kind: inventory.KindBlueprint, Transport: inventory.TransportOCI, Reference: "ghcr.io/windsorcli/core", Version: "v0.9.0"},
		{Kind: inventory.KindChart, Transport: inventory.TransportHTTP, Reference: "https://kubernetes.github.io/ingress-nginx", Name: "ingress-nginx", Version: "4.15.1", Destination: "registry.example.com/windsor/ingress-nginx:4.15.1"},
		{Kind: inventory.KindChart, Transport: inventory.TransportOCI, Reference: "ghcr.io/openebs/charts/openebs", Name: "openebs", Version: "4.6.2", Destination: "registry.example.com/windsor/openebs:4.6.2"},
		{Kind: inventory.KindChart, Transport: inventory.TransportOCI, Reference: "registry.example.com/windsor/kyverno", Name: "kyverno", Version: "3.9.2", Destination: "registry.example.com/windsor/kyverno:3.9.2"},
		{Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "quay.io/coreos/etcd", Version: "v3.7.2", Digest: "sha256:abc", Destination: "mirror.test:5000/coreos/etcd:v3.7.2@sha256:abc"},
		{Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "docker.io/library/busybox", Version: "1.37"},
		{Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "mirror.test:5000/app", Digest: "sha256:def", Destination: "mirror.test:5000/app@sha256:def"},
	}}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestEntry_Upstream(t *testing.T) {
	t.Run("FormatsEachKind", func(t *testing.T) {
		// Given one entry of each transport
		inv := testInventory()

		// When Upstream is called on each
		got := []string{inv.Artifacts[0].Upstream(), inv.Artifacts[1].Upstream(), inv.Artifacts[2].Upstream(), inv.Artifacts[4].Upstream()}

		// Then each has its pull reference
		want := []string{
			"ghcr.io/windsorcli/core:v0.9.0",
			"https://kubernetes.github.io/ingress-nginx/ingress-nginx:4.15.1",
			"oci://ghcr.io/openebs/charts/openebs:4.6.2",
			"quay.io/coreos/etcd:v3.7.2@sha256:abc",
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("entry %d: expected %q, got %q", i, want[i], got[i])
			}
		}
	})

	t.Run("ReturnsThePlainURLOfAFile", func(t *testing.T) {
		// Given a file with a digest
		entry := inventory.Entry{
			Kind: inventory.KindFile, Transport: inventory.TransportHTTP, Name: "node.ova",
			Reference: "https://files.example.com/v1/node.ova", Digest: "sha256:abc",
		}

		// When Upstream is called
		got := entry.Upstream()

		// Then the reference is a URL that an HTTP client can fetch
		if got != "https://files.example.com/v1/node.ova" {
			t.Errorf("expected the plain URL, got %q", got)
		}
	})
}

func TestFluxMirror(t *testing.T) {
	t.Run("WritesExactTagSelectors", func(t *testing.T) {
		// Given an inventory with charts, images and a blueprint
		inv := testInventory()

		// When FluxMirror is called
		cfg, notes, err := inventory.FluxMirror(inv, "oci://registry.example.com/windsor/")

		// Then HTTP charts are charts entries and OCI artifacts select their exact tag
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if cfg.APIVersion != inventory.FluxMirrorAPIVersion || cfg.Kind != "Config" {
			t.Errorf("unexpected header: %+v", cfg)
		}
		if len(cfg.Charts) != 1 || cfg.Charts[0] != (inventory.FluxMirrorChart{Name: "ingress-nginx", Source: "https://kubernetes.github.io/ingress-nginx", Destination: "oci://registry.example.com/windsor", Version: "4.15.1"}) {
			t.Errorf("unexpected charts: %+v", cfg.Charts)
		}
		if len(cfg.Artifacts) != 2 {
			t.Fatalf("expected 2 artifacts, got %+v", cfg.Artifacts)
		}
		openebs := cfg.Artifacts[0]
		if openebs.Source != "ghcr.io/openebs/charts/openebs" || openebs.Destination != "registry.example.com/windsor/openebs" || len(openebs.Selector.Tags) != 1 || openebs.Selector.Tags[0] != "4.6.2" || !openebs.IncludeReferrers {
			t.Errorf("unexpected chart artifact: %+v", openebs)
		}
		if cfg.Artifacts[1].Destination != "mirror.test:5000/coreos/etcd" {
			t.Errorf("unexpected image artifact: %+v", cfg.Artifacts[1])
		}

		// And the YAML selector is a tags list with no regex
		out, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatalf("expected no marshal error, got %v", err)
		}
		if !strings.Contains(string(out), "tags:\n    - 4.6.2\n") || strings.Contains(string(out), "regex") {
			t.Errorf("expected a tags selector, got:\n%s", out)
		}

		// And each left-out artifact gives a note
		joined := strings.Join(notes, "\n")
		for _, want := range []string{"kyverno:3.9.2 is already in registry.example.com/windsor", "busybox:1.37 has no destination", "app@sha256:def has no tag"} {
			if !strings.Contains(joined, want) {
				t.Errorf("expected note %q in:\n%s", want, joined)
			}
		}
	})

	t.Run("IncludesReferrersUnlessTheImageHasNoReferrers", func(t *testing.T) {
		// Given one image with referrers and one image with no referrers
		inv := inventory.Inventory{Artifacts: []inventory.Entry{
			{Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "docker.elastic.co/beats/filebeat", Version: "9.0.0", Destination: "mirror.test:5000/beats/filebeat:9.0.0", NoReferrers: true},
			{Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "quay.io/coreos/etcd", Version: "v3.7.2", Destination: "mirror.test:5000/coreos/etcd:v3.7.2"},
		}}

		// When FluxMirror is called
		cfg, _, err := inventory.FluxMirror(inv, "")

		// Then only the image with no referrers turns off includeReferrers
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(cfg.Artifacts) != 2 || cfg.Artifacts[0].IncludeReferrers || !cfg.Artifacts[1].IncludeReferrers {
			t.Fatalf("unexpected artifacts: %+v", cfg.Artifacts)
		}
	})

	t.Run("WritesBlueprintsAsArtifacts", func(t *testing.T) {
		// Given a tagged blueprint and a blueprint with only a digest, both with a destination
		inv := inventory.Inventory{Artifacts: []inventory.Entry{
			{Kind: inventory.KindBlueprint, Transport: inventory.TransportOCI, Reference: "ghcr.io/windsorcli/core", Version: "v0.9.0", Destination: "mirror.test:5000/windsorcli/core:v0.9.0"},
			{Kind: inventory.KindBlueprint, Transport: inventory.TransportOCI, Reference: "ghcr.io/windsorcli/extra", Digest: "sha256:abc", Destination: "mirror.test:5000/windsorcli/extra@sha256:abc"},
		}}

		// When FluxMirror is called
		cfg, notes, err := inventory.FluxMirror(inv, "")

		// Then the tagged blueprint selects its tag with referrers
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		want := inventory.FluxMirrorArtifact{
			Source:           "ghcr.io/windsorcli/core",
			Destination:      "mirror.test:5000/windsorcli/core",
			Selector:         inventory.FluxMirrorSelector{Tags: []string{"v0.9.0"}},
			IncludeReferrers: true,
		}
		if len(cfg.Artifacts) != 1 || cfg.Artifacts[0].Source != want.Source || cfg.Artifacts[0].Destination != want.Destination ||
			len(cfg.Artifacts[0].Selector.Tags) != 1 || cfg.Artifacts[0].Selector.Tags[0] != "v0.9.0" || !cfg.Artifacts[0].IncludeReferrers {
			t.Fatalf("expected %+v, got %+v", want, cfg.Artifacts)
		}

		// And the blueprint with no tag gives a note
		if joined := strings.Join(notes, "\n"); !strings.Contains(joined, "blueprint ghcr.io/windsorcli/extra@sha256:abc has no tag") {
			t.Errorf("expected a note for the untagged blueprint, got:\n%s", joined)
		}
	})

	t.Run("NeedsChartsToForCharts", func(t *testing.T) {
		// Given an inventory with charts
		inv := testInventory()

		// When FluxMirror is called without a chart registry
		_, _, err := inventory.FluxMirror(inv, "")

		// Then an error asks for --charts-to
		if err == nil || !strings.Contains(err.Error(), "--charts-to") {
			t.Fatalf("expected a --charts-to error, got %v", err)
		}
	})
}

func TestListLines(t *testing.T) {
	t.Run("WritesDestinationAndUpstream", func(t *testing.T) {
		// Given an inventory
		inv := testInventory()

		// When ListLines is called
		lines := strings.Split(strings.TrimSuffix(inventory.ListLines(inv), "\n"), "\n")

		// Then each artifact has one tab-separated line
		if len(lines) != len(inv.Artifacts) {
			t.Fatalf("expected %d lines, got %d", len(inv.Artifacts), len(lines))
		}
		if lines[2] != "registry.example.com/windsor/openebs:4.6.2\toci://ghcr.io/openebs/charts/openebs:4.6.2" {
			t.Errorf("unexpected line %q", lines[2])
		}
		if lines[0] != "\tghcr.io/windsorcli/core:v0.9.0" {
			t.Errorf("unexpected line %q", lines[0])
		}
	})
}
