// The references_test file tests that a build uses only the files of the artifact.
// It uses the plan command because only a plan builds an artifact.

package directory_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/integration/fakes"
)

// =============================================================================
// Test Setup
// =============================================================================

// pushKustomization stores an artifact whose layer apps has the given kustomization, plugin, and base.
func (s *setup) pushKustomization(t *testing.T, kustomization, plugin string) {
	t.Helper()
	s.pushFiles(t,
		fakes.File{Name: "kustomize/apps/kustomization.yaml", Content: kustomization},
		fakes.File{Name: "kustomize/apps/all.yaml", Content: settings},
		fakes.File{Name: "kustomize/apps/plugin.yaml", Content: plugin},
		fakes.File{Name: "kustomize/apps/plugins/kustomization.yaml", Content: "resources: [../plugin.yaml]\n"},
	)
}

// expectNoBuild fails the test unless the plan refused the kustomization for the given reason.
func (s *setup) expectNoBuild(t *testing.T, document *outcomev1.Document, reason string) {
	t.Helper()
	if d := layerOf(t, document, "apps").Deletes; d.Reason != outcomev1.ReasonBuildFailed {
		t.Errorf("expected a build failure, got %+v", d)
	}
	if !strings.Contains(s.out.String(), reason) {
		t.Errorf("expected the reason %q, got %s", reason, s.out.String())
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestPlan_RemoteReferences(t *testing.T) {
	t.Run("RunsNoCommandOfTheArtifact", func(t *testing.T) {
		// Given a resource whose git options run a command
		s := newInstalled(t)
		marker := filepath.ToSlash(filepath.Join(t.TempDir(), "marker"))
		s.pushKustomization(t, "resources: [\"file:///missing//sub?ref=--upload-pack=touch%20"+marker+"%3B\"]\n", "")

		// When a plan runs
		document := s.plan(t)

		// Then the build fails and the command did not run
		s.expectNoBuild(t, document, "the field resources of a kustomization in the artifact has a remote reference")
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("expected no file from the command, got %v", err)
		}
	})

	t.Run("SendsNoRequest", func(t *testing.T) {
		requests := atomic.Int64{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(server.Close)
		remote := server.URL + "/x"
		const local = "resources: [all.yaml]\n"
		transformer := "apiVersion: builtin\nkind: PatchTransformer\nmetadata: {name: remote}\npath: " + remote + "\n"
		for name, test := range map[string]struct{ kustomization, plugin string }{
			"Resource":      {"resources: ['" + remote + "']\n", ""},
			"Base":          {"bases: ['" + remote + "']\n", ""},
			"Component":     {local + "components: ['" + remote + "']\n", ""},
			"Crd":           {local + "crds: ['" + remote + "']\n", ""},
			"Configuration": {local + "configurations: ['" + remote + "']\n", ""},
			"OpenAPI":       {local + "openapi: {path: '" + remote + "'}\n", ""},
			"Patch":         {local + "patches: [{path: '" + remote + "'}]\n", ""},
			"JSONPatch": {
				local + "patchesJson6902: [{path: '" + remote + "', target: {kind: ConfigMap, version: v1}}]\n", "",
			},
			"MergePatch":       {local + "patchesStrategicMerge: ['" + remote + "']\n", ""},
			"Replacement":      {local + "replacements: [{path: '" + remote + "'}]\n", ""},
			"GeneratorFile":    {"configMapGenerator: [{name: a, files: ['key=" + remote + "']}]\n", ""},
			"GeneratorEnv":     {"secretGenerator: [{name: a, envs: ['" + remote + "']}]\n", ""},
			"GeneratorOldEnv":  {"configMapGenerator: [{name: a, env: '" + remote + "'}]\n", ""},
			"FieldInOtherCase": {"Resources: ['" + remote + "']\n", ""},
			"PluginFile":       {local + "transformers: [plugin.yaml]\n", transformer},
			"PluginReference":  {local + "transformers: ['" + remote + "']\n", ""},
			"PluginFieldInOtherCase": {
				local + "transformers: [plugin.yaml]\n", strings.ReplaceAll(transformer, "path:", "PATH:"),
			},
			"InlinePlugin": {
				local + "transformers:\n  - |\n    " +
					strings.ReplaceAll(strings.TrimSpace(transformer), "\n", "\n    ") + "\n", "",
			},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a kustomization with a URL
				s := newInstalled(t)
				s.pushKustomization(t, test.kustomization, test.plugin)

				// When a plan runs
				document := s.plan(t)

				// Then the build fails before a request
				s.expectNoBuild(t, document, "has a remote reference")
				if count := requests.Swap(0); count != 0 {
					t.Errorf("expected no request, got %d", count)
				}
			})
		}
	})

	t.Run("RefusesEachFormOfARepository", func(t *testing.T) {
		for _, reference := range []string{
			"git::https://git.example.test/a", "GIT::ssh://git.example.test/a", "ssh://git.example.test/a",
			"HTTPS://git.example.test/a", "git@git.example.test:a/b", "git@git.example.test/a", "a@git.example.test:b",
			"github.com/example/a", "GitHub.com:example/a", "file:///a//b",
		} {
			t.Run(reference, func(t *testing.T) {
				// Given a kustomization with a resource that is in a repository
				s := newInstalled(t)
				s.pushKustomization(t, "resources: ['"+reference+"']\n", "")

				// When a plan runs
				document := s.plan(t)

				// Then the build fails
				s.expectNoBuild(t, document, "has a remote reference")
			})
		}
	})

	t.Run("RefusesAPluginDirectory", func(t *testing.T) {
		// Given a kustomization that builds the configuration of a transformer
		s := newInstalled(t)
		s.pushKustomization(t, "resources: [all.yaml]\ntransformers: [plugins]\n", "")

		// When a plan runs
		document := s.plan(t)

		// Then the build fails
		s.expectNoBuild(t, document, "whose plugin configuration is a directory")
	})

	t.Run("BuildsURLsThatAreData", func(t *testing.T) {
		// Given a patch, a label transformer, and a resource name with the text of a URL
		s := newInstalled(t)
		s.pushKustomization(t, `resources: [all.yaml]
patches:
  - target: {kind: ConfigMap}
    patch: |
      - op: add
        path: /metadata/annotations
        value: {docs: "https://example.test/docs"}
transformers: [plugin.yaml]
`, `apiVersion: builtin
kind: AnnotationsTransformer
metadata: {name: annotations}
annotations: {home: "https://example.test"}
fieldSpecs: [{path: metadata/annotations, create: true}]
`)

		// When a plan runs
		document := s.plan(t)

		// Then the build succeeds
		if d := layerOf(t, document, "apps").Deletes; d.Status != outcomev1.DeletesKnown {
			t.Errorf("expected known deletes, got %+v: %s", d, s.out.String())
		}
	})
}
