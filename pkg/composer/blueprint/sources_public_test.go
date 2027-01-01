package blueprint_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/blueprint"
)

// =============================================================================
// Test Setup
// =============================================================================

const coreURL = "oci://ghcr.io/acme/core:v1.0.0"

// withCoreSource publishes a core artifact at coreURL and writes a user blueprint that declares it.
func (f *fixture) withCoreSource(t *testing.T) {
	t.Helper()
	f.project(t)
	f.publish(t, coreURL, map[string]string{"_template/blueprint.yaml": blueprintHeader + "metadata:\n  name: core\n"})
	f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: local\nsources:\n- name: core\n  url: "+coreURL+"\n")
}

const (
	managerURL = "oci://ghcr.io/acme/manager:v1.0.0"
	nextURL    = "oci://ghcr.io/acme/core:v2.0.0"
)

// withNestedCore publishes a core artifact at coreURL and a manager artifact at managerURL that
// names core in its sources. The project has no local template and no user blueprint.
func (f *fixture) withNestedCore(t *testing.T) {
	t.Helper()
	f.write(t, "windsor.yaml", "version: v1alpha1\n")
	f.write(t, "contexts/local/values.yaml", "platform: docker\n")
	f.publish(t, coreURL, map[string]string{"_template/blueprint.yaml": blueprintHeader + "metadata:\n  name: core\n"})
	f.publish(t, managerURL, map[string]string{"_template/blueprint.yaml": blueprintHeader + "metadata:\n  name: manager\nsources:\n- name: core\n  url: " + coreURL + "\n"})
}

// readUserBlueprint returns the content of the local context's blueprint.yaml.
func (f *fixture) readUserBlueprint(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.root, "contexts", "local", "blueprint.yaml"))
	if err != nil {
		t.Fatalf("read blueprint.yaml: %v", err)
	}
	return string(data)
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestWrite(t *testing.T) {
	t.Run("WritesTheReferentialForm", func(t *testing.T) {
		// Given a composed blueprint with a kustomization
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")
		h := f.mustLoad(t)

		// When the blueprint is written
		if err := h.Write(); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file holds a header comment, metadata, and sources, but no components
		got := f.readUserBlueprint(t)
		want := "# This file selects and overrides components from underlying blueprint sources.\n" +
			"# To see the fully rendered blueprint, run: windsor show blueprint\n" +
			blueprintHeader +
			"metadata:\n  name: local\n  description: Blueprint for the local context\n" +
			"sources:\n- name: template\n  install: true\n"
		if got != want {
			t.Errorf("expected\n%s\ngot\n%s", want, got)
		}
	})

	t.Run("KeepsAnExistingFileWithoutOverwrite", func(t *testing.T) {
		// Given an existing user blueprint
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)
		before := f.readUserBlueprint(t)

		// When the blueprint is written without overwrite
		_ = h.Write()

		// Then the file is unchanged
		if got := f.readUserBlueprint(t); got != before {
			t.Errorf("expected the file unchanged, got\n%s", got)
		}
	})

	t.Run("ReplacesAnExistingFileWithOverwrite", func(t *testing.T) {
		// Given an existing user blueprint without a description
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)

		// When the blueprint is written with overwrite
		if err := h.Write(true); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file holds the composed metadata
		if got := f.readUserBlueprint(t); !strings.Contains(got, "description: Blueprint for the local context") {
			t.Errorf("expected the composed description, got\n%s", got)
		}
	})

	t.Run("RecordsInitURLsAsInstalledSources", func(t *testing.T) {
		// Given a published artifact and no user blueprint
		f := newFixture(t)
		f.write(t, "windsor.yaml", "version: v1alpha1\n")
		f.write(t, "contexts/local/values.yaml", "platform: docker\n")
		f.publish(t, coreURL, map[string]string{"_template/blueprint.yaml": blueprintHeader + "metadata:\n  name: core\n"})

		// When the blueprint is loaded from the artifact's URL and written
		h := f.mustLoad(t, coreURL)
		if err := h.Write(); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file declares the artifact as an installed source
		if got := f.readUserBlueprint(t); !strings.Contains(got, "- name: core\n  url: "+coreURL+"\n  install: true\n") {
			t.Errorf("expected an installed core source, got\n%s", got)
		}
	})

	t.Run("LeavesOutASourceThatOnlyTheInitBlueprintNames", func(t *testing.T) {
		// Given a manager artifact that names core
		f := newFixture(t)
		f.withNestedCore(t)

		// When the blueprint is loaded from the manager URL and written
		h := f.mustLoad(t, managerURL)
		if err := h.Write(); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file declares manager only
		got := f.readUserBlueprint(t)
		if !strings.Contains(got, "- name: manager\n") || strings.Contains(got, "name: core") {
			t.Errorf("expected only the manager source, got\n%s", got)
		}
	})

	t.Run("KeepsANamedSourceThatAnotherBlueprintAlsoNames", func(t *testing.T) {
		// Given a manager artifact that names core
		f := newFixture(t)
		f.withNestedCore(t)

		// When the user names both blueprints
		h := f.mustLoad(t, managerURL, coreURL)
		if err := h.Write(); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file declares both
		got := f.readUserBlueprint(t)
		if !strings.Contains(got, "name: manager\n") || !strings.Contains(got, "name: core\n") {
			t.Errorf("expected manager and core, got\n%s", got)
		}
	})

	t.Run("KeepsADeclaredSourceThatAnotherBlueprintNames", func(t *testing.T) {
		// Given a user blueprint that declares manager and core
		f := newFixture(t)
		f.withNestedCore(t)
		f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: local\nsources:\n- name: manager\n  url: "+managerURL+"\n- name: core\n  url: "+coreURL+"\n")

		// When the blueprint is written with overwrite
		h := f.mustLoad(t)
		if err := h.Write(true); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file still declares core
		if got := f.readUserBlueprint(t); !strings.Contains(got, "name: core\n") {
			t.Errorf("expected the declared core source, got\n%s", got)
		}
	})

	t.Run("KeepsASourceThatTheLocalTemplateNames", func(t *testing.T) {
		// Given a local template that names core, and no user blueprint
		f := newFixture(t)
		f.withNestedCore(t)
		f.write(t, "contexts/_template/blueprint.yaml", blueprintHeader+"metadata:\n  name: site\nsources:\n- name: core\n  url: "+coreURL+"\n")

		// When the blueprint is written
		h := f.mustLoad(t)
		if err := h.Write(); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file declares core too, so upgrade can move it
		got := f.readUserBlueprint(t)
		if !strings.Contains(got, "name: template\n") || !strings.Contains(got, "name: core\n") {
			t.Errorf("expected the template and core sources, got\n%s", got)
		}
	})

	t.Run("FollowsTheNestedPinOfANewerBlueprint", func(t *testing.T) {
		// Given a context written from manager
		f := newFixture(t)
		f.withNestedCore(t)
		if err := f.mustLoad(t, managerURL).Write(); err != nil {
			t.Fatalf("Write: %v", err)
		}
		f.publish(t, nextURL, map[string]string{"_template/blueprint.yaml": blueprintHeader + "metadata:\n  name: core\n"})
		f.publish(t, "oci://ghcr.io/acme/manager:v2.0.0", map[string]string{"_template/blueprint.yaml": blueprintHeader + "metadata:\n  name: manager\nsources:\n- name: core\n  url: " + nextURL + "\n"})
		f.write(t, "contexts/local/blueprint.yaml", strings.Replace(f.readUserBlueprint(t), "manager:v1.0.0", "manager:v2.0.0", 1))

		// When the context moves to the newer manager
		h := f.mustLoad(t)

		// Then core follows the pin of that manager
		for _, source := range h.Generate().Sources {
			if source.Name == "core" {
				if source.Url != nextURL {
					t.Errorf("expected %s, got %s", nextURL, source.Url)
				}
				return
			}
		}
		t.Error("expected a core source")
	})

	t.Run("KeepsASourceThatTwoBlueprintsPinDifferently", func(t *testing.T) {
		// Given a manager artifact and an other artifact that name different versions of core
		f := newFixture(t)
		f.withNestedCore(t)
		otherURL := "oci://ghcr.io/acme/other:v1.0.0"
		f.publish(t, nextURL, map[string]string{"_template/blueprint.yaml": blueprintHeader + "metadata:\n  name: core\n"})
		f.publish(t, otherURL, map[string]string{"_template/blueprint.yaml": blueprintHeader + "metadata:\n  name: other\nsources:\n- name: core\n  url: " + nextURL + "\n"})

		// When the blueprint is loaded from both and written
		h := f.mustLoad(t, managerURL, otherURL)
		if err := h.Write(); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file declares core, so one version loads on each run
		if got := f.readUserBlueprint(t); !strings.Contains(got, "name: core\n") {
			t.Errorf("expected a core source, got\n%s", got)
		}
	})

	t.Run("FailsBeforeABlueprintComposes", func(t *testing.T) {
		// Given a handler that has not loaded a blueprint
		f := newFixture(t)
		h := blueprint.NewBlueprintHandler(f.runtime, f.artifact)

		// When the blueprint is written
		err := h.Write()

		// Then an error is returned
		if err == nil {
			t.Error("expected an error")
		}
	})
}

func TestGetDeclaredSources(t *testing.T) {
	t.Run("ReturnsTheUserBlueprintSources", func(t *testing.T) {
		// Given a user blueprint that declares the core source
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)

		// When the declared sources are read
		got, err := h.GetDeclaredSources()

		// Then the core source is returned
		if err != nil || len(got) != 1 || got[0].Name != "core" || got[0].Url != coreURL {
			t.Errorf("expected the core source, got %+v (err=%v)", got, err)
		}
	})
}

func TestRetargetSource(t *testing.T) {
	t.Run("ReturnsThePreviousURLAndRepointsTheSource", func(t *testing.T) {
		// Given a loaded blueprint with the core source
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)

		// When the source is retargeted to a newer tag
		prev, err := h.RetargetSource("core", "oci://ghcr.io/acme/core:v1.2.0")

		// Then the previous URL is returned and the composed source uses the new one
		if err != nil || prev != coreURL {
			t.Fatalf("expected previous URL %s, got %q (err=%v)", coreURL, prev, err)
		}
		if got := h.Generate().Sources[0].Url; got != "oci://ghcr.io/acme/core:v1.2.0" {
			t.Errorf("expected the new URL, got %s", got)
		}
	})

	t.Run("RejectsAnUndeclaredSource", func(t *testing.T) {
		// Given a loaded blueprint with the core source
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)

		// When a source the blueprint does not declare is retargeted
		_, err := h.RetargetSource("other", "oci://ghcr.io/acme/other:v1.0.0")

		// Then an error names the source and hints at blueprint.yaml
		if !strings.Contains(hintOf(err), "blueprint.yaml") || !strings.Contains(err.Error(), `source "other" is not declared`) {
			t.Errorf("expected an undeclared-source error, got %v", err)
		}
	})

	t.Run("RejectsAURLWithoutATag", func(t *testing.T) {
		// Given a loaded blueprint with the core source
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)

		// When the source is retargeted to a URL with no tag
		_, err := h.RetargetSource("core", "oci://ghcr.io/acme/core")

		// Then an error reports the missing version
		if err == nil || !strings.Contains(err.Error(), "missing a version") {
			t.Errorf("expected a missing-version error, got %v", err)
		}
	})

	t.Run("FailsBeforeABlueprintComposes", func(t *testing.T) {
		// Given a handler that has not loaded a blueprint
		f := newFixture(t)
		h := blueprint.NewBlueprintHandler(f.runtime, f.artifact)

		// When a source is retargeted
		_, err := h.RetargetSource("core", coreURL)

		// Then an error is returned
		if err == nil {
			t.Error("expected an error")
		}
	})
}

func TestUpgradeSourcesToLatest(t *testing.T) {
	t.Run("MovesASourceToTheNewestStableTag", func(t *testing.T) {
		// Given the core source at v1.0.0 and newer stable and prerelease tags
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)
		f.tags = []string{"v1.0.0", "v1.1.0", "v2.0.0-rc.1"}

		// When the sources are upgraded
		got, err := h.UpgradeSourcesToLatest()

		// Then the source moves to the newest stable tag, and the prerelease is skipped
		want := []blueprint.SourceUpgrade{{Name: "core", From: coreURL, To: "oci://ghcr.io/acme/core:v1.1.0"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("expected %+v, got %+v (err=%v)", want, got, err)
		}
		if url := h.Generate().Sources[0].Url; url != "oci://ghcr.io/acme/core:v1.1.0" {
			t.Errorf("expected the composed source at v1.1.0, got %s", url)
		}
	})

	t.Run("PersistsTheUpgradeOnAnOverwrite", func(t *testing.T) {
		// Given an upgraded core source
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)
		f.tags = []string{"v1.1.0"}
		_, _ = h.UpgradeSourcesToLatest()

		// When the blueprint is written with overwrite
		if err := h.Write(true); err != nil {
			t.Fatalf("Write: %v", err)
		}

		// Then the file declares the new URL
		if got := f.readUserBlueprint(t); !strings.Contains(got, "url: oci://ghcr.io/acme/core:v1.1.0") {
			t.Errorf("expected the upgraded URL, got\n%s", got)
		}
	})

	t.Run("ChangesNothingWhenTheSourceIsCurrent", func(t *testing.T) {
		// Given the core source at its newest tag
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)
		f.tags = []string{"v0.9.0", "v1.0.0"}

		// When the sources are upgraded
		got, err := h.UpgradeSourcesToLatest()

		// Then no upgrade is reported
		if err != nil || len(got) != 0 {
			t.Errorf("expected no upgrades, got %+v (err=%v)", got, err)
		}
	})

	t.Run("SkipsSourcesThatAreNotOCI", func(t *testing.T) {
		// Given only the local template source
		f := newFixture(t)
		f.project(t)
		h := f.mustLoad(t)
		f.tags = []string{"v9.0.0"}

		// When the sources are upgraded
		got, err := h.UpgradeSourcesToLatest()

		// Then no upgrade is reported
		if err != nil || len(got) != 0 {
			t.Errorf("expected no upgrades, got %+v (err=%v)", got, err)
		}
	})

	t.Run("FailsBeforeABlueprintComposes", func(t *testing.T) {
		// Given a handler that has not loaded a blueprint
		f := newFixture(t)
		h := blueprint.NewBlueprintHandler(f.runtime, f.artifact)

		// When the sources are upgraded
		_, err := h.UpgradeSourcesToLatest()

		// Then an error is returned
		if err == nil {
			t.Error("expected an error")
		}
	})
}

func TestAddChangelogUrls(t *testing.T) {
	const nextURL = "oci://ghcr.io/acme/core:v1.1.0"

	t.Run("SetsTheChangelogUrlFromTheCachedMetadata", func(t *testing.T) {
		// Given a cached core v1.1.0 artifact whose metadata.yaml sets changelogUrl
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)
		f.publish(t, nextURL, map[string]string{"metadata.yaml": "name: core\nchangelogUrl: https://github.com/acme/core/releases\n"})

		// When the changelog URLs are added to the upgrade of core
		got := h.AddChangelogUrls([]blueprint.SourceUpgrade{{Name: "core", From: coreURL, To: nextURL}})

		// Then the upgrade carries the changelog URL of the new version
		want := []blueprint.SourceUpgrade{{Name: "core", From: coreURL, To: nextURL, ChangelogUrl: "https://github.com/acme/core/releases"}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("expected %+v, got %+v", want, got)
		}
	})

	t.Run("LeavesTheChangelogUrlEmptyWhenTheMetadataSetsNone", func(t *testing.T) {
		// Given a cached core v1.1.0 artifact whose metadata.yaml has no changelogUrl
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)
		f.publish(t, nextURL, map[string]string{"metadata.yaml": "name: core\n"})

		// When the changelog URLs are added to the upgrade of core
		got := h.AddChangelogUrls([]blueprint.SourceUpgrade{{Name: "core", From: coreURL, To: nextURL}})

		// Then the changelog URL is empty
		if len(got) != 1 || got[0].ChangelogUrl != "" {
			t.Errorf("expected one upgrade with no changelog URL, got %+v", got)
		}
	})

	t.Run("LeavesTheChangelogUrlEmptyWhenTheArtifactIsNotCached", func(t *testing.T) {
		// Given no cached artifact for core v1.1.0
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)

		// When the changelog URLs are added to the upgrade of core
		got := h.AddChangelogUrls([]blueprint.SourceUpgrade{{Name: "core", From: coreURL, To: nextURL}})

		// Then the changelog URL is empty
		if len(got) != 1 || got[0].ChangelogUrl != "" {
			t.Errorf("expected one upgrade with no changelog URL, got %+v", got)
		}
	})

	t.Run("LeavesTheChangelogUrlEmptyForASourceThatIsNotOCI", func(t *testing.T) {
		// Given a change to a git source
		f := newFixture(t)
		f.withCoreSource(t)
		h := f.mustLoad(t)

		// When the changelog URLs are added to that change
		got := h.AddChangelogUrls([]blueprint.SourceUpgrade{{Name: "core", From: coreURL, To: "https://github.com/acme/core.git"}})

		// Then the changelog URL is empty
		if len(got) != 1 || got[0].ChangelogUrl != "" {
			t.Errorf("expected one change with no changelog URL, got %+v", got)
		}
	})
}
