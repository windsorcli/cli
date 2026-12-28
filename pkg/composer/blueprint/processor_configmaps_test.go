package blueprint_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Test Setup
// =============================================================================

type configMapFixture struct {
	mocks        *ProcessorTestMocks
	processor    *blueprint.BaseBlueprintProcessor
	projectRoot  string
	templateRoot string
}

func setupConfigMapFixture(t *testing.T) *configMapFixture {
	t.Helper()
	mocks := setupProcessorMocks(t)
	projectRoot := mocks.Runtime.ProjectRoot
	templateRoot := filepath.Join(projectRoot, "contexts", "_template")
	mocks.Runtime.TemplateRoot = templateRoot
	return &configMapFixture{
		mocks:        mocks,
		processor:    blueprint.NewBlueprintProcessor(mocks.Runtime),
		projectRoot:  projectRoot,
		templateRoot: templateRoot,
	}
}

// collect processes one facet with one flux system that holds entries, and returns its ConfigMaps.
func (f *configMapFixture) collect(t *testing.T, entries map[string]blueprintv1alpha1.ConfigMapEntry) (map[string]blueprintv1alpha1.ConfigMapEntry, error) {
	t.Helper()
	return f.collectFrom(t, f.templateRoot, entries)
}

// collectFrom is collect for a facet whose template root is root.
func (f *configMapFixture) collectFrom(t *testing.T, root string, entries map[string]blueprintv1alpha1.ConfigMapEntry) (map[string]blueprintv1alpha1.ConfigMapEntry, error) {
	t.Helper()
	facets := []blueprintv1alpha1.Facet{{
		Metadata: blueprintv1alpha1.Metadata{Name: "grafana"},
		Path:     filepath.Join(root, "facets", "grafana.yaml"),
		Root:     root,
		FluxSystems: []blueprintv1alpha1.FluxSystem{{
			Name:       "grafana",
			Install:    &blueprintv1alpha1.Kustomization{},
			ConfigMaps: entries,
		}},
	}}
	target := &blueprintv1alpha1.Blueprint{}
	if _, err := processFacets(f.processor, target, facets); err != nil {
		return nil, err
	}
	if len(target.FluxSystems) != 1 {
		t.Fatalf("Expected 1 flux system, got %d", len(target.FluxSystems))
	}
	return target.FluxSystems[0].ConfigMaps, nil
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("Failed to create folder: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("Failed to write file: %v", err)
	}
}

// symlinkOrSkip creates a symlink at link that points to target. It skips the test when the system refuses.
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("Failed to create folder: %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("Symlinks are not available: %v", err)
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProcessor_ConfigMaps(t *testing.T) {
	t.Run("EvaluatesDataAndReadsProjectFiles", func(t *testing.T) {
		// Given a data value from config and a project-root pattern that matches two files
		f := setupConfigMapFixture(t)
		f.mocks.ConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"app": map[string]any{"title": "Main"}}, nil
		}
		writeTestFile(t, filepath.Join(f.projectRoot, "dashboards", "main.json"), `{"a":1}`)
		writeTestFile(t, filepath.Join(f.projectRoot, "dashboards", "other.json"), `{"b":"${x}"}`)
		writeTestFile(t, filepath.Join(f.projectRoot, "dashboards", "notes.txt"), "skip")

		// When collecting the ConfigMap
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"dashboards": {Data: map[string]string{"title": "${app.title}"}, Files: []string{"dashboards/*.json"}},
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then data holds the evaluated value and FileData holds the raw file content by base name
		entry := configMaps["dashboards"]
		if entry.Data["title"] != "Main" {
			t.Errorf("Expected title Main, got %q", entry.Data["title"])
		}
		if len(entry.FileData) != 2 || entry.FileData["main.json"] != `{"a":1}` || entry.FileData["other.json"] != `{"b":"${x}"}` {
			t.Errorf("Expected two raw file keys, got %v", entry.FileData)
		}
	})

	t.Run("ResolvesTemplatePatternFromFacetFolder", func(t *testing.T) {
		// Given a ./ pattern and a blueprint file beside the facet file
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.templateRoot, "facets", "files", "app.conf"), "raw=${x}")

		// When collecting without input
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"app": {Files: []string{"./files/*.conf"}},
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the file content stays raw
		if got := configMaps["app"].FileData["app.conf"]; got != "raw=${x}" {
			t.Errorf("Expected raw content, got %q", got)
		}
	})

	t.Run("TemplatesOnlyBlueprintFilesWithInput", func(t *testing.T) {
		// Given input, a blueprint file, and a project file that both hold an expression
		f := setupConfigMapFixture(t)
		f.mocks.ConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"app": map[string]any{"title": "Main"}}, nil
		}
		writeTestFile(t, filepath.Join(f.templateRoot, "facets", "files", "app.conf"), "title=${input.title}")
		writeTestFile(t, filepath.Join(f.projectRoot, "conf", "user.conf"), "title=${input.title}")

		// When collecting with input
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"app": {Input: "${app}", Files: []string{"./files/*.conf", "conf/*.conf"}},
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then only the blueprint file is templated
		data := configMaps["app"].FileData
		if data["app.conf"] != "title=Main" {
			t.Errorf("Expected templated blueprint file, got %q", data["app.conf"])
		}
		if data["user.conf"] != "title=${input.title}" {
			t.Errorf("Expected raw project file, got %q", data["user.conf"])
		}
	})

	t.Run("LaterPatternReplacesEarlierKey", func(t *testing.T) {
		// Given two patterns that match files with the same base name
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.templateRoot, "facets", "files", "app.conf"), "default")
		writeTestFile(t, filepath.Join(f.projectRoot, "conf", "app.conf"), "override")

		// When collecting
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"app": {Files: []string{"./files/*.conf", "conf/*.conf"}},
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the later pattern wins
		if got := configMaps["app"].FileData["app.conf"]; got != "override" {
			t.Errorf("Expected override, got %q", got)
		}
	})

	t.Run("SkipsDotFilesDotFoldersAndContexts", func(t *testing.T) {
		// Given matches in a dot folder, a dot file, and contexts/
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.projectRoot, "conf", "keep.conf"), "keep")
		writeTestFile(t, filepath.Join(f.projectRoot, "conf", ".hidden.conf"), "hidden")
		writeTestFile(t, filepath.Join(f.projectRoot, ".git", "x.conf"), "git")
		writeTestFile(t, filepath.Join(f.projectRoot, "contexts", "x.conf"), "context")

		// When collecting with patterns that match each of them
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"app": {Files: []string{"conf/*.conf", "*/x.conf"}},
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then only the plain file is read
		data := configMaps["app"].FileData
		if len(data) != 1 || data["keep.conf"] != "keep" {
			t.Errorf("Expected only keep.conf, got %v", data)
		}
	})

	t.Run("LeavesFileDataEmptyWhenNothingMatches", func(t *testing.T) {
		// Given a pattern that matches no file
		f := setupConfigMapFixture(t)

		// When collecting
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"app": {Files: []string{"conf/*.conf"}},
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the entry exists with no file keys
		entry, ok := configMaps["app"]
		if !ok || entry.FileData != nil {
			t.Errorf("Expected an entry with nil FileData, got %+v (present %v)", entry, ok)
		}
	})

	t.Run("MarksDeferredDataKey", func(t *testing.T) {
		// Given a data value that the evaluator defers
		f := setupConfigMapFixture(t)
		realEvaluate := f.mocks.Evaluator.EvaluateFunc
		f.mocks.Evaluator.EvaluateFunc = func(expression, facetPath string, scope map[string]any, evaluateDeferred bool) (any, error) {
			if strings.Contains(expression, "terraform_output") {
				return evaluator.DeferredValue{Expression: expression}, nil
			}
			return realEvaluate(expression, facetPath, scope, evaluateDeferred)
		}

		// When collecting
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"settings": {Data: map[string]string{"endpoint": "${terraform_output('cluster', 'endpoint')}"}},
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the expression stays and its path is deferred
		if got := configMaps["settings"].Data["endpoint"]; got != "${terraform_output('cluster', 'endpoint')}" {
			t.Errorf("Expected the expression kept, got %q", got)
		}
		if !f.processor.GetDeferredPaths()["flux.grafana.configmaps.settings.endpoint"] {
			t.Errorf("Expected the data path deferred, got %v", f.processor.GetDeferredPaths())
		}
	})

	t.Run("RefusesInvalidPatterns", func(t *testing.T) {
		cases := map[string]string{
			"/etc/*.conf":           "is absolute",
			"conf/**/*.conf":        "contains **",
			"conf/./x.conf":         "starts with a dot",
			".config/*.conf":        "starts with a dot",
			"contexts/local/*.yaml": "starts under contexts/",
			"Contexts/local/*.yaml": "starts under contexts/",
			"./../../../x/*.conf":   "resolves outside the template root",
		}
		for pattern, want := range cases {
			t.Run(pattern, func(t *testing.T) {
				// Given a pattern that breaks a rule
				f := setupConfigMapFixture(t)

				// When collecting
				_, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{pattern}}})

				// Then the error names the ConfigMap and the rule
				if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), `configMap "app"`) {
					t.Errorf("Expected error with %q, got %v", want, err)
				}
			})
		}
	})

	t.Run("RefusesTwoMatchesWithOneKeyInOnePattern", func(t *testing.T) {
		// Given one pattern that matches two files with the same base name
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.projectRoot, "apps", "a", "app.conf"), "a")
		writeTestFile(t, filepath.Join(f.projectRoot, "apps", "b", "app.conf"), "b")

		// When collecting
		_, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"apps/*/app.conf"}}})

		// Then the error names the key
		if err == nil || !strings.Contains(err.Error(), `same key "app.conf"`) {
			t.Errorf("Expected duplicate key error, got %v", err)
		}
	})

	t.Run("RefusesSymlinkOutsideRoot", func(t *testing.T) {
		// Given a project file that is a symlink to a file outside the project root
		f := setupConfigMapFixture(t)
		outside := filepath.Join(t.TempDir(), "secret.conf")
		writeTestFile(t, outside, "secret")
		if err := os.MkdirAll(filepath.Join(f.projectRoot, "conf"), 0o755); err != nil {
			t.Fatalf("Failed to create folder: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(f.projectRoot, "conf", "link.conf")); err != nil {
			t.Skipf("Symlinks are not available: %v", err)
		}

		// When collecting
		_, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"conf/*.conf"}}})

		// Then the symlink is refused
		if err == nil || !strings.Contains(err.Error(), "is a symlink to") {
			t.Errorf("Expected symlink error, got %v", err)
		}
	})

	assertReasonRefused := func(t *testing.T, f *configMapFixture, pattern, reason string) {
		t.Helper()
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{pattern}}})
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("Expected the error to contain %q, got %v with FileData %v", reason, err, configMaps["app"].FileData)
		}
		if err != nil && strings.Contains(err.Error(), "invented") {
			t.Errorf("Expected no file content in the error, got %v", err)
		}
	}

	assertCredentialRefused := func(t *testing.T, f *configMapFixture, pattern, directory string) {
		t.Helper()
		assertReasonRefused(t, f, pattern, "which is in the credential directory "+directory)
	}

	t.Run("RefusesSymlinkToEachCredentialDirectoryOfEachContext", func(t *testing.T) {
		// Given an invented credential file in each credential directory of two contexts
		directories := map[string]string{
			".aws":       "contexts/%s/.aws/credentials",
			".azure":     "contexts/%s/.azure/msal_token_cache.json",
			".gcp":       "contexts/%s/.gcp/service-accounts/default.json",
			".kube":      "contexts/%s/.kube/config",
			".omni":      "contexts/%s/.omni/config",
			".talos":     "contexts/%s/.talos/config",
			".terraform": ".windsor/contexts/%s/.terraform/cluster/terraform.tfstate",
			".tfstate":   ".windsor/contexts/%s/.tfstate/cluster/terraform.tfstate",
			".vsphere":   "contexts/%s/.vsphere/sessions/session",
		}

		// When a pattern matches a symlink to the file, or a file below a symlink to its folder
		// Then each match is refused and the error names the directory
		for directory, pattern := range directories {
			for _, contextName := range []string{"local", "production"} {
				f := setupConfigMapFixture(t)
				credential := filepath.Join(f.projectRoot, filepath.FromSlash(strings.ReplaceAll(pattern, "%s", contextName)))
				writeTestFile(t, credential, "invented")
				symlinkOrSkip(t, credential, filepath.Join(f.projectRoot, "conf", "link.yaml"))
				symlinkOrSkip(t, filepath.Dir(credential), filepath.Join(f.projectRoot, "linked"))
				assertCredentialRefused(t, f, "conf/*.yaml", directory)
				assertCredentialRefused(t, f, "linked/*", directory)
			}
		}
	})

	t.Run("RefusesSymlinkToCredentialDirectoryInAnotherLetterCase", func(t *testing.T) {
		// Given a symlink to a credential directory with a name in another letter case
		f := setupConfigMapFixture(t)
		credential := filepath.Join(f.projectRoot, "contexts", "local", ".KuBe", "config")
		writeTestFile(t, credential, "invented")
		symlinkOrSkip(t, credential, filepath.Join(f.projectRoot, "conf", "link.yaml"))

		// When a pattern matches the symlink
		// Then the match is refused
		assertCredentialRefused(t, f, "conf/*.yaml", ".kube")
	})

	t.Run("RefusesTemplateSymlinkToCredentialDirectory", func(t *testing.T) {
		// Given a blueprint symlink to a credential directory in the template root
		f := setupConfigMapFixture(t)
		credential := filepath.Join(f.templateRoot, ".kube", "config")
		writeTestFile(t, credential, "invented")
		symlinkOrSkip(t, credential, filepath.Join(f.templateRoot, "facets", "files", "link.yaml"))

		// When a blueprint pattern matches the symlink
		// Then the match is refused
		assertCredentialRefused(t, f, "./files/*.yaml", ".kube")
	})

	t.Run("RefusesSymlinkToEachSecretFileOfEachContext", func(t *testing.T) {
		// Given a symlink to each secret file with invented content in two contexts
		for _, name := range []string{".env", "terraform/.env", "secrets.yaml", "secrets.yml"} {
			for _, contextName := range []string{"local", "team/production"} {
				f := setupConfigMapFixture(t)
				secretFile := filepath.Join(f.projectRoot, "contexts", contextName, filepath.FromSlash(name))
				writeTestFile(t, secretFile, "invented")
				symlinkOrSkip(t, secretFile, filepath.Join(f.projectRoot, "conf", "link.yaml"))

				// When a pattern matches the symlink
				// Then the match is refused and the error names the file
				assertReasonRefused(t, f, "conf/*.yaml", "which is the context secret file "+name)
			}
		}
	})

	t.Run("RefusesSecretFileBelowASymlinkToAContext", func(t *testing.T) {
		// Given a symlink to a context directory with a secret file
		f := setupConfigMapFixture(t)
		directory := filepath.Join(f.projectRoot, "contexts", "local")
		writeTestFile(t, filepath.Join(directory, "secrets.yaml"), "invented")
		symlinkOrSkip(t, directory, filepath.Join(f.projectRoot, "linked"))

		// When a pattern matches the secret file through the symlink
		// Then the match is refused
		assertReasonRefused(t, f, "linked/*.yaml", "which is the context secret file secrets.yaml")
	})

	t.Run("RefusesSymlinkToSecretFileInAnotherLetterCase", func(t *testing.T) {
		// Given a symlink to a secret file with a name in another letter case
		f := setupConfigMapFixture(t)
		secretFile := filepath.Join(f.projectRoot, "contexts", "local", "Secrets.YAML")
		writeTestFile(t, secretFile, "invented")
		symlinkOrSkip(t, secretFile, filepath.Join(f.projectRoot, "conf", "link.yaml"))

		// When a pattern matches the symlink
		// Then the match is refused
		assertReasonRefused(t, f, "conf/*.yaml", "which is the context secret file secrets.yaml")
	})

	t.Run("RefusesSecretFileUnderAContextsBaseDirectory", func(t *testing.T) {
		// Given a secret file in a context directory that is not directly below the project root
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.projectRoot, "infra", "contexts", "local", "secrets.yaml"), "invented")

		// When a pattern matches the secret file with no symlink
		// Then the match is refused
		assertReasonRefused(t, f, "infra/contexts/local/*.yaml", "secrets.yaml is the context secret file secrets.yaml")
	})

	t.Run("ReadsSymlinkToEncryptedSecretsFile", func(t *testing.T) {
		// Given a symlink to an encrypted secrets file
		f := setupConfigMapFixture(t)
		target := filepath.Join(f.projectRoot, "contexts", "local", "secrets.enc.yaml")
		writeTestFile(t, target, "encrypted")
		symlinkOrSkip(t, target, filepath.Join(f.projectRoot, "conf", "link.yaml"))

		// When collecting
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"conf/*.yaml"}}})

		// Then the ConfigMap holds the content of the target
		if err != nil || configMaps["app"].FileData["link.yaml"] != "encrypted" {
			t.Errorf("Expected the target content, got %v and error %v", configMaps["app"].FileData, err)
		}
	})

	t.Run("ReadsSymlinkToOrdinaryFile", func(t *testing.T) {
		// Given a symlink to a file in a folder whose name only resembles a credential directory
		f := setupConfigMapFixture(t)
		target := filepath.Join(f.projectRoot, "shared", ".kubernetes", "app.yaml")
		writeTestFile(t, target, "ordinary")
		symlinkOrSkip(t, target, filepath.Join(f.projectRoot, "conf", "link.yaml"))

		// When collecting
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"conf/*.yaml"}}})

		// Then the ConfigMap holds the content of the target
		if err != nil || configMaps["app"].FileData["link.yaml"] != "ordinary" {
			t.Errorf("Expected the target content, got %v and error %v", configMaps["app"].FileData, err)
		}
	})

	t.Run("RefusesBrokenSymlink", func(t *testing.T) {
		// Given a project file that is a symlink to a file that does not exist
		f := setupConfigMapFixture(t)
		if err := os.MkdirAll(filepath.Join(f.projectRoot, "conf"), 0o755); err != nil {
			t.Fatalf("Failed to create folder: %v", err)
		}
		if err := os.Symlink(filepath.Join(f.projectRoot, "conf", "missing.txt"), filepath.Join(f.projectRoot, "conf", "link.conf")); err != nil {
			t.Skipf("Symlinks are not available: %v", err)
		}

		// When collecting
		_, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"conf/*.conf"}}})

		// Then the symlink is refused
		if err == nil || !strings.Contains(err.Error(), "a file that does not exist") {
			t.Errorf("Expected broken symlink error, got %v", err)
		}
	})

	t.Run("RefusesFileLargerThanLimit", func(t *testing.T) {
		// Given a project file that is larger than the ConfigMap limit
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.projectRoot, "conf", "big.conf"), strings.Repeat("a", 1<<20+1))

		// When collecting
		_, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"conf/*.conf"}}})

		// Then the file is refused before it is read
		if err == nil || !strings.Contains(err.Error(), "larger than the ConfigMap limit") {
			t.Errorf("Expected size error, got %v", err)
		}
	})

	t.Run("RefusesFileThatIsNotRegular", func(t *testing.T) {
		// Given a project file that is a named pipe
		f := setupConfigMapFixture(t)
		mkfifo, err := exec.LookPath("mkfifo")
		if err != nil {
			t.Skip("mkfifo is not available")
		}
		if err := os.MkdirAll(filepath.Join(f.projectRoot, "conf"), 0o755); err != nil {
			t.Fatalf("Failed to create folder: %v", err)
		}
		pipe := filepath.Join(f.projectRoot, "conf", "pipe.conf")
		if out, err := exec.Command(mkfifo, pipe).CombinedOutput(); err != nil {
			t.Skipf("mkfifo failed: %v: %s", err, out)
		}
		if info, err := os.Lstat(pipe); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Skip("mkfifo did not create a named pipe")
		}

		// When collecting
		_, err = f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"conf/*.conf"}}})

		// Then the pipe is refused and not read
		if err == nil || !strings.Contains(err.Error(), "is not a regular file") {
			t.Errorf("Expected not-regular error, got %v", err)
		}
	})

	t.Run("RefusesFileThatIsNotUTF8", func(t *testing.T) {
		// Given a binary project file
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.projectRoot, "conf", "bin.conf"), "\xff\xfe")

		// When collecting
		_, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"conf/*.conf"}}})

		// Then the file is refused
		if err == nil || !strings.Contains(err.Error(), "is not valid UTF-8 text") {
			t.Errorf("Expected UTF-8 error, got %v", err)
		}
	})

	t.Run("RefusesKeysThatKubernetesRejects", func(t *testing.T) {
		// Given a data key and a file name with a space
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.projectRoot, "conf", "my app.conf"), "x")

		// When collecting each of them
		_, dataErr := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Data: map[string]string{"bad key": "x"}}})
		_, fileErr := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{"app": {Files: []string{"conf/*.conf"}}})

		// Then both keys are refused
		if dataErr == nil || !strings.Contains(dataErr.Error(), `key "bad key" of data key`) {
			t.Errorf("Expected data key error, got %v", dataErr)
		}
		if fileErr == nil || !strings.Contains(fileErr.Error(), `key "my app.conf" of file`) {
			t.Errorf("Expected file key error, got %v", fileErr)
		}
	})

	t.Run("RecordsProjectFilesOfLocalTemplateFacet", func(t *testing.T) {
		// Given a local template facet with a project-root pattern and a ./ pattern
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.projectRoot, "automations", "a.py"), "a")
		writeTestFile(t, filepath.Join(f.projectRoot, "automations", "b.py"), "b")
		writeTestFile(t, filepath.Join(f.templateRoot, "facets", "files", "c.py"), "c")

		// When collecting the ConfigMap
		configMaps, err := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"scripts": {Files: []string{"automations/*.py", "./files/*.py"}},
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then ProjectFiles lists only the project-root matches, relative to the project root
		got := configMaps["scripts"].ProjectFiles
		want := []string{"automations/a.py", "automations/b.py"}
		if len(got) != 1 || !slices.Equal(got["automations/*.py"], want) {
			t.Errorf("Expected %v for automations/*.py only, got %v", want, got)
		}
	})

	t.Run("RecordsNoProjectFilesForOtherFacets", func(t *testing.T) {
		// Given a facet from another template root, and a local facet whose pattern matches nothing
		f := setupConfigMapFixture(t)
		writeTestFile(t, filepath.Join(f.projectRoot, "automations", "a.py"), "a")
		otherRoot := filepath.Join(t.TempDir(), "_template")

		// When collecting each of them
		other, otherErr := f.collectFrom(t, otherRoot, map[string]blueprintv1alpha1.ConfigMapEntry{
			"scripts": {Files: []string{"automations/*.py"}},
		})
		empty, emptyErr := f.collect(t, map[string]blueprintv1alpha1.ConfigMapEntry{
			"scripts": {Files: []string{"missing/*.py"}},
		})

		// Then neither entry has ProjectFiles
		if otherErr != nil || emptyErr != nil {
			t.Fatalf("Expected no errors, got %v and %v", otherErr, emptyErr)
		}
		if other["scripts"].ProjectFiles != nil || empty["scripts"].ProjectFiles != nil {
			t.Errorf("Expected nil ProjectFiles, got %v and %v", other["scripts"].ProjectFiles, empty["scripts"].ProjectFiles)
		}
		if other["scripts"].FileData["a.py"] != "a" {
			t.Errorf("Expected the other facet to still read a.py, got %v", other["scripts"].FileData)
		}
	})
}

func TestProjectFileWarnings(t *testing.T) {
	t.Run("NamesPatternAndFiles", func(t *testing.T) {
		// Given two flux systems, one with project files on two ConfigMaps
		bp := &blueprintv1alpha1.Blueprint{FluxSystems: []blueprintv1alpha1.FluxSystem{
			{Name: "plain", ConfigMaps: map[string]blueprintv1alpha1.ConfigMapEntry{"x": {}}},
			{Name: "home", ConfigMaps: map[string]blueprintv1alpha1.ConfigMapEntry{
				"scripts": {ProjectFiles: map[string][]string{"automations/*.py": {"automations/a.py", "automations/b.py"}}},
				"configs": {ProjectFiles: map[string][]string{"conf/*.yaml": {"conf/c.yaml"}}},
			}},
		}}

		// When building the warnings
		warnings := blueprint.ProjectFileWarnings(bp)

		// Then each pattern has one warning, in ConfigMap name order, that names its files and the fix
		if len(warnings) != 2 {
			t.Fatalf("Expected 2 warnings, got %v", warnings)
		}
		if !strings.Contains(warnings[0], `ConfigMap "configs" of flux system "home"`) || !strings.Contains(warnings[0], "conf/c.yaml") {
			t.Errorf("Expected the configs warning first, got %q", warnings[0])
		}
		if !strings.Contains(warnings[1], `"automations/*.py", which matches automations/a.py, automations/b.py`) {
			t.Errorf("Expected the pattern and both files, got %q", warnings[1])
		}
		if !strings.Contains(warnings[1], "Move them under contexts/_template and start the pattern with ./.") {
			t.Errorf("Expected the remediation, got %q", warnings[1])
		}
	})

	t.Run("NilBlueprintHasNoWarnings", func(t *testing.T) {
		// Given no blueprint
		// When building the warnings
		warnings := blueprint.ProjectFileWarnings(nil)

		// Then there are none
		if warnings != nil {
			t.Errorf("Expected nil, got %v", warnings)
		}
	})
}
