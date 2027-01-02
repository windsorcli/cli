package evaluator_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Test Setup
// =============================================================================

// fileScope is a project on disk with a facet in its template root, plus a directory outside it.
type fileScope struct {
	subject      evaluator.ExpressionEvaluator
	projectRoot  string
	templateRoot string
	outside      string
	facet        string
}

// setupFileScope writes one file in each of the template root, the project root and an outside directory.
func setupFileScope(t *testing.T) *fileScope {
	t.Helper()

	base := t.TempDir()
	projectRoot := filepath.Join(base, "project")
	templateRoot := filepath.Join(projectRoot, "contexts", "_template")
	outside := filepath.Join(base, "outside")
	writeScopeFile(t, filepath.Join(templateRoot, "data.yaml"), "from: template")
	writeScopeFile(t, filepath.Join(projectRoot, "project.yaml"), "from: project")
	writeScopeFile(t, filepath.Join(outside, "secret.yaml"), "from: outside")

	return &fileScope{
		subject:      evaluator.NewExpressionEvaluator(config.NewMockConfigHandler(), projectRoot, templateRoot),
		projectRoot:  projectRoot,
		templateRoot: templateRoot,
		outside:      outside,
		facet:        filepath.Join(templateRoot, "facets", "test.yaml"),
	}
}

// writeScopeFile writes content to path, creating parent directories.
func writeScopeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// symlinkOrSkip creates a symlink, or skips the test where symlinks aren't allowed.
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestExpressionEvaluator_Evaluate_FileScope checks that the file helpers refuse paths outside the roots and
// credential or secret files, however they're spelled.
func TestExpressionEvaluator_Evaluate_FileScope(t *testing.T) {
	helperNames := []string{"file", "yaml", "yamlString"}

	call := func(helper, path string) string {
		if helper == "yamlString" {
			return helper + `("` + filepath.ToSlash(path) + `", {})`
		}
		return helper + `("` + filepath.ToSlash(path) + `")`
	}

	assertRefused := func(t *testing.T, scope *fileScope, helper, path, facet string) {
		t.Helper()
		expression := `${` + call(helper, path) + `}`
		result, err := scope.subject.Evaluate(expression, facet, nil, false)
		if err == nil {
			t.Fatalf("Expected %s to be refused, got result %v", expression, result)
		}
		for _, want := range []string{helper + "()", filepath.ToSlash(path), scope.projectRoot, scope.templateRoot, facet} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Expected error to contain %q, got: %v", want, err)
			}
		}
	}

	assertReads := func(t *testing.T, scope *fileScope, path, facet, want string) {
		t.Helper()
		for _, helper := range helperNames {
			expression := `${string(` + call(helper, path) + `)}`
			result, err := scope.subject.Evaluate(expression, facet, nil, false)
			if err != nil {
				t.Fatalf("Expected %s to succeed, got: %v", expression, err)
			}
			if text, _ := result.(string); !strings.Contains(text, want) {
				t.Errorf("Expected %s to contain %q, got %v", expression, want, result)
			}
		}
	}

	t.Run("RefusesAbsolutePathOutsideTheRoots", func(t *testing.T) {
		// Given a file outside the roots
		scope := setupFileScope(t)

		// When each helper gets its absolute path
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, filepath.Join(scope.outside, "secret.yaml"), scope.facet)
		}
	})

	t.Run("RefusesAbsolutePathInsideTheProject", func(t *testing.T) {
		// Given a file in the project root
		scope := setupFileScope(t)

		// When each helper gets its absolute path
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, filepath.Join(scope.projectRoot, "project.yaml"), scope.facet)
		}
	})

	t.Run("RefusesNetworkPathWithoutAFileSystemCall", func(t *testing.T) {
		// Given an evaluator that records each file status call
		scope := setupFileScope(t)
		var calls []string
		scope.subject.(*evaluator.DefaultExpressionEvaluator).Shims.Stat = func(name string) (os.FileInfo, error) {
			calls = append(calls, name)
			return nil, os.ErrNotExist
		}

		// When each helper gets a network path
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, "//host.invalid/share/secret.yaml", scope.facet)
		}

		// Then no helper asks the file system about it
		if len(calls) != 0 {
			t.Errorf("Expected no file status calls, got %v", calls)
		}
	})

	t.Run("RefusesParentPathThatLeavesTheRoots", func(t *testing.T) {
		// Given a relative path from the facet to a file outside the roots
		scope := setupFileScope(t)

		// When each helper gets that path
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, "../../../../outside/secret.yaml", scope.facet)
		}
	})

	t.Run("RefusesParentPathWithoutAFacet", func(t *testing.T) {
		// Given a relative path from the project root to a file outside the roots
		scope := setupFileScope(t)

		// When each helper gets that path with no facet
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, "../outside/secret.yaml", "")
		}
	})

	t.Run("RefusesSymlinkThatLeavesTheRoots", func(t *testing.T) {
		// Given a symlink in the template root that points outside the roots
		scope := setupFileScope(t)
		symlinkOrSkip(t, filepath.Join(scope.outside, "secret.yaml"), filepath.Join(scope.templateRoot, "facets", "link.yaml"))

		// When each helper reads the symlink
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, "link.yaml", scope.facet)
		}
	})

	t.Run("RefusesSymlinkedFileThatIsAlsoInTemplateData", func(t *testing.T) {
		// Given template data that holds the content of a symlink to outside
		scope := setupFileScope(t)
		symlinkOrSkip(t, filepath.Join(scope.outside, "secret.yaml"), filepath.Join(scope.templateRoot, "facets", "link.yaml"))
		scope.subject.SetTemplateData(map[string][]byte{"facets/link.yaml": []byte("from: outside")})

		// When each helper reads the symlink
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, "link.yaml", scope.facet)
		}
	})

	assertReasonRefused := func(t *testing.T, scope *fileScope, path, facet, reason string) {
		t.Helper()
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, path, facet)
			_, err := scope.subject.Evaluate(`${`+call(helper, path)+`}`, facet, nil, false)
			if err == nil || !strings.Contains(err.Error(), reason) {
				t.Errorf("Expected the error to contain %q, got: %v", reason, err)
			}
			if err != nil && strings.Contains(err.Error(), "invented") {
				t.Errorf("Expected no file content in the error, got: %v", err)
			}
		}
	}

	assertCredentialRefused := func(t *testing.T, scope *fileScope, path, facet, directory string) {
		t.Helper()
		assertReasonRefused(t, scope, path, facet, "in the credential directory "+directory)
	}

	assertSecretFileRefused := func(t *testing.T, scope *fileScope, path, facet, name string) {
		t.Helper()
		assertReasonRefused(t, scope, path, facet, "the context secret file "+name)
	}

	t.Run("RefusesEachCredentialDirectoryOfEachContext", func(t *testing.T) {
		// Given an invented credential file in each credential directory of two contexts
		scope := setupFileScope(t)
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

		// When each helper reads the file from a facet and from no facet
		// Then each helper returns an error that names the directory
		for directory, pattern := range directories {
			for _, contextName := range []string{"local", "production"} {
				path := strings.ReplaceAll(pattern, "%s", contextName)
				writeScopeFile(t, filepath.Join(scope.projectRoot, filepath.FromSlash(path)), "from: invented")
				assertCredentialRefused(t, scope, "../../../"+path, scope.facet, directory)
				assertCredentialRefused(t, scope, path, "", directory)
			}
		}
	})

	t.Run("RefusesCredentialDirectoryUnderAContextsBaseDirectory", func(t *testing.T) {
		// Given a context directory that is not directly below the project root
		scope := setupFileScope(t)
		writeScopeFile(t, filepath.Join(scope.projectRoot, "infra", "contexts", "local", ".kube", "config"), "from: invented")

		// When each helper reads the invented kubeconfig
		// Then each helper returns an error
		assertCredentialRefused(t, scope, "infra/contexts/local/.kube/config", "", ".kube")
	})

	t.Run("RefusesCredentialPathWithParentSegments", func(t *testing.T) {
		// Given an invented kubeconfig
		scope := setupFileScope(t)
		writeScopeFile(t, filepath.Join(scope.projectRoot, "contexts", "local", ".kube", "config"), "from: invented")

		// When each helper reads it through a path that enters and leaves other directories
		// Then each helper returns an error
		assertCredentialRefused(t, scope, "../../local/terraform/../.kube/cache/../config", scope.facet, ".kube")
	})

	t.Run("RefusesCredentialDirectoryInAnotherLetterCase", func(t *testing.T) {
		// Given a credential directory with a name in another letter case
		scope := setupFileScope(t)
		writeScopeFile(t, filepath.Join(scope.projectRoot, "contexts", "local", ".KuBe", "config"), "from: invented")

		// When each helper reads the file in it
		// Then each helper returns an error
		assertCredentialRefused(t, scope, "../../local/.KuBe/config", scope.facet, ".kube")
	})

	t.Run("RefusesAnotherSpellingThatTheFileSystemAccepts", func(t *testing.T) {
		// Given a file system that treats a ligature as the letters s and t
		scope := setupFileScope(t)
		state := filepath.Join(scope.projectRoot, ".windsor", "contexts", "local")
		writeScopeFile(t, filepath.Join(state, ".tfstate", "terraform.tfstate"), "from: invented")
		if _, err := os.Stat(filepath.Join(state, ".tf\ufb06ate")); err != nil {
			t.Skip("the file system does not accept the other spelling")
		}

		// When each helper reads the file through the ligature
		// Then each helper returns an error
		assertCredentialRefused(t, scope, ".windsor/contexts/local/.tf\ufb06ate/terraform.tfstate", "", ".tfstate")
	})

	t.Run("RefusesSymlinkToACredentialFile", func(t *testing.T) {
		// Given a symlink in the template root to an invented kubeconfig
		scope := setupFileScope(t)
		kubeconfig := filepath.Join(scope.projectRoot, "contexts", "local", ".kube", "config")
		writeScopeFile(t, kubeconfig, "from: invented")
		symlinkOrSkip(t, kubeconfig, filepath.Join(scope.templateRoot, "facets", "link.yaml"))

		// When each helper reads the symlink
		// Then each helper returns an error
		assertCredentialRefused(t, scope, "link.yaml", scope.facet, ".kube")
	})

	t.Run("RefusesSymlinkToACredentialDirectory", func(t *testing.T) {
		// Given a symlink in the template root to the directory of an invented kubeconfig
		scope := setupFileScope(t)
		directory := filepath.Join(scope.projectRoot, "contexts", "local", ".kube")
		writeScopeFile(t, filepath.Join(directory, "config"), "from: invented")
		symlinkOrSkip(t, directory, filepath.Join(scope.templateRoot, "facets", "linked"))

		// When each helper reads the file through the symlink
		// Then each helper returns an error
		assertCredentialRefused(t, scope, "linked/config", scope.facet, ".kube")
	})

	t.Run("RefusesCredentialFileThatIsAlsoInTemplateData", func(t *testing.T) {
		// Given template data that holds the content of an invented kubeconfig
		scope := setupFileScope(t)
		writeScopeFile(t, filepath.Join(scope.templateRoot, ".kube", "config"), "from: invented")
		scope.subject.SetTemplateData(map[string][]byte{".kube/config": []byte("from: invented")})

		// When each helper reads the file
		// Then each helper returns an error
		assertCredentialRefused(t, scope, "../.kube/config", scope.facet, ".kube")
	})

	t.Run("KeepsCredentialContentOutWhenOnlyTemplateDataHasIt", func(t *testing.T) {
		// Given template data for a credential path that is not on disk
		scope := setupFileScope(t)
		scope.subject.SetTemplateData(map[string][]byte{".kube/config": []byte("from: invented")})

		// When each helper reads the path from a facet and from no facet
		// Then no helper returns the content
		for _, helper := range helperNames {
			for _, facet := range []string{scope.facet, ""} {
				result, err := scope.subject.Evaluate(`${string(`+call(helper, "../.kube/config")+`)}`, facet, nil, false)
				if text, _ := result.(string); strings.Contains(text, "invented") {
					t.Errorf("Expected %s() to keep the content out, got %v", helper, result)
				}
				if err != nil && strings.Contains(err.Error(), "invented") {
					t.Errorf("Expected no file content in the error, got: %v", err)
				}
			}
		}
	})

	t.Run("RefusesEachSecretFileOfEachContext", func(t *testing.T) {
		// Given each secret file with invented content in two contexts
		scope := setupFileScope(t)

		// When each helper reads the file from a facet and from no facet
		// Then each helper returns an error that names the file
		for _, name := range []string{".env", "terraform/.env", "secrets.yaml", "secrets.yml"} {
			for _, contextName := range []string{"local", "production"} {
				path := "contexts/" + contextName + "/" + name
				writeScopeFile(t, filepath.Join(scope.projectRoot, filepath.FromSlash(path)), "from: invented")
				assertSecretFileRefused(t, scope, "../../../"+path, scope.facet, name)
				assertSecretFileRefused(t, scope, path, "", name)
			}
		}
	})

	t.Run("RefusesSecretFileUnderAContextsBaseDirectory", func(t *testing.T) {
		// Given a context directory that is not directly below the project root
		scope := setupFileScope(t)
		writeScopeFile(t, filepath.Join(scope.projectRoot, "infra", "contexts", "local", "secrets.yaml"), "from: invented")

		// When each helper reads the secret file
		// Then each helper returns an error
		assertSecretFileRefused(t, scope, "infra/contexts/local/secrets.yaml", "", "secrets.yaml")
	})

	t.Run("RefusesSecretFileOfAContextWithASlashInItsName", func(t *testing.T) {
		// Given a context named team/production with each secret file
		scope := setupFileScope(t)

		// When each helper reads the file
		// Then each helper returns an error that names the file
		for _, name := range []string{".env", "terraform/.env", "secrets.yaml", "secrets.yml"} {
			path := "contexts/team/production/" + name
			writeScopeFile(t, filepath.Join(scope.projectRoot, filepath.FromSlash(path)), "from: invented")
			assertReasonRefused(t, scope, path, "", "the context secret file")
		}
	})

	t.Run("RefusesTemplateDataFromASymlinkToASecretFile", func(t *testing.T) {
		// Given template data that the loader read through symlinks to a secret file
		scope := setupFileScope(t)
		secret := filepath.Join(scope.projectRoot, "contexts", "local", "secrets.yaml")
		writeScopeFile(t, secret, "from: invented")
		symlinkOrSkip(t, secret, filepath.Join(scope.templateRoot, "_template", "prefixed.yaml"))
		symlinkOrSkip(t, secret, filepath.Join(scope.templateRoot, "facets", "sub", "link.yaml"))
		scope.subject.SetTemplateData(map[string][]byte{
			"_template/prefixed.yaml": []byte("from: invented"),
			"facets/sub/link.yaml":    []byte("from: invented"),
		})

		// When each helper reads a path that differs from the path of the template data
		// Then each helper returns an error
		assertSecretFileRefused(t, scope, "../prefixed.yaml", scope.facet, "secrets.yaml")
		assertRefused(t, scope, "yaml", "contexts/_template/prefixed.yaml", "")
		for _, helper := range helperNames {
			result, err := scope.subject.Evaluate(`${`+call(helper, `sub\\link.yaml`)+`}`, scope.facet, nil, false)
			if err == nil || !strings.Contains(err.Error(), "the context secret file secrets.yaml") {
				t.Errorf("Expected %s() to refuse the file, got %v and error %v", helper, result, err)
			}
		}
	})

	t.Run("RefusesSecretFileThatExistsOnlyInTemplateData", func(t *testing.T) {
		// Given template data with the key of a secret file that is not on disk
		scope := setupFileScope(t)
		scope.subject.SetTemplateData(map[string][]byte{"contexts/local/secrets.yaml": []byte("from: invented")})

		// When each helper reads the key
		// Then each helper returns an error
		assertSecretFileRefused(t, scope, "../contexts/local/secrets.yaml", scope.facet, "secrets.yaml")
	})

	t.Run("ReadsProjectFileForABackslashPathWithNoFacet", func(t *testing.T) {
		// Given a project file and template data with the same name after slash conversion
		scope := setupFileScope(t)
		writeScopeFile(t, filepath.Join(scope.projectRoot, `dir\a.yaml`), "from: project")
		scope.subject.SetTemplateData(map[string][]byte{"dir/a.yaml": []byte("from: template")})

		// When yaml() reads the backslash path with no facet
		result, err := scope.subject.Evaluate(`${yaml("dir\\a.yaml").from}`, "", nil, false)

		// Then it returns the project file
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != "project" {
			t.Errorf("Expected project, got %v", result)
		}
	})

	t.Run("RefusesSecretFileInAnotherLetterCase", func(t *testing.T) {
		// Given secret files with paths in another letter case
		scope := setupFileScope(t)
		paths := map[string]string{
			".env":           "contexts/local/.ENV",
			"terraform/.env": "contexts/staging/Terraform/.Env",
			"secrets.yaml":   "infra/Contexts/local/Secrets.YAML",
		}

		// When each helper reads them
		// Then each helper returns an error
		for name, path := range paths {
			writeScopeFile(t, filepath.Join(scope.projectRoot, filepath.FromSlash(path)), "from: invented")
			assertSecretFileRefused(t, scope, path, "", name)
		}
	})

	t.Run("RefusesSymlinkToASecretFile", func(t *testing.T) {
		// Given symlinks in the template root to a secret file and to a context directory
		scope := setupFileScope(t)
		directory := filepath.Join(scope.projectRoot, "contexts", "local")
		writeScopeFile(t, filepath.Join(directory, ".env"), "from: invented")
		symlinkOrSkip(t, filepath.Join(directory, ".env"), filepath.Join(scope.templateRoot, "facets", "link.yaml"))
		symlinkOrSkip(t, directory, filepath.Join(scope.templateRoot, "facets", "linked"))

		// When each helper reads the secret file through each symlink
		// Then each helper returns an error
		assertSecretFileRefused(t, scope, "link.yaml", scope.facet, ".env")
		assertSecretFileRefused(t, scope, "linked/.env", scope.facet, ".env")
	})

	t.Run("RefusesSecretFileThatIsASymlink", func(t *testing.T) {
		// Given a secret file that is a symlink to an ordinary project file
		scope := setupFileScope(t)
		target := filepath.Join(scope.projectRoot, "shared", "values.txt")
		writeScopeFile(t, target, "from: invented")
		link := filepath.Join(scope.projectRoot, "contexts", "local", "secrets.yaml")
		symlinkOrSkip(t, target, link)

		// When each helper reads the secret file
		// Then each helper returns an error
		assertSecretFileRefused(t, scope, "../../local/secrets.yaml", scope.facet, "secrets.yaml")
	})

	t.Run("ReadsFilesThatAreNotContextSecretFiles", func(t *testing.T) {
		// Given encrypted, template, and ordinary files with names that resemble a secret file
		scope := setupFileScope(t)
		paths := []string{
			"contexts/local/secrets.enc.yaml",
			"contexts/local/secrets.enc.yml",
			"contexts/local/values.yaml",
			"contexts/_template/secrets.yaml",
			"contexts/secrets.yaml",
			"kustomize/app/secrets.yaml",
		}

		// When the helpers read them
		// Then they return the content
		for _, path := range paths {
			writeScopeFile(t, filepath.Join(scope.projectRoot, filepath.FromSlash(path)), "from: ordinary")
			assertReads(t, scope, path, "", "ordinary")
		}
	})

	t.Run("ReadsNamesThatOnlyResembleACredentialDirectory", func(t *testing.T) {
		// Given template files with names that contain the name of a credential directory
		scope := setupFileScope(t)
		paths := []string{"kube/config.yaml", ".kube-docs/config.yaml", "terraform/data.yaml", "settings.kube"}

		// When the helpers read them
		// Then they return the content
		for _, path := range paths {
			writeScopeFile(t, filepath.Join(scope.templateRoot, filepath.FromSlash(path)), "from: template")
			assertReads(t, scope, "../"+path, scope.facet, "template")
		}
	})

	t.Run("ReadsWhenAParentOfTheRootsHasACredentialName", func(t *testing.T) {
		// Given a project below a directory with the name of a credential directory
		projectRoot := filepath.Join(t.TempDir(), ".aws", "project")
		templateRoot := filepath.Join(projectRoot, "contexts", "_template")
		writeScopeFile(t, filepath.Join(templateRoot, "data.yaml"), "from: template")
		scope := &fileScope{subject: evaluator.NewExpressionEvaluator(config.NewMockConfigHandler(), projectRoot, templateRoot)}

		// When the helpers read a template file
		// Then they return its content
		assertReads(t, scope, "../data.yaml", filepath.Join(templateRoot, "facets", "test.yaml"), "template")
	})

	t.Run("ReadsTemplateRelativePath", func(t *testing.T) {
		// Given a file in the template root
		scope := setupFileScope(t)

		// When the helpers read it relative to the facet
		// Then they return its content
		assertReads(t, scope, "../data.yaml", scope.facet, "template")
	})

	t.Run("ReadsProjectRelativePath", func(t *testing.T) {
		// Given a file in the project root
		scope := setupFileScope(t)

		// When the helpers read it from the facet and from no facet
		// Then they return its content
		assertReads(t, scope, "../../../project.yaml", scope.facet, "project")
		assertReads(t, scope, "project.yaml", "", "project")
	})

	t.Run("ReadsThroughARootThatIsASymlink", func(t *testing.T) {
		// Given a project root that is a symlink to the project
		scope := setupFileScope(t)
		link := filepath.Join(t.TempDir(), "linked")
		symlinkOrSkip(t, scope.projectRoot, link)
		templateRoot := filepath.Join(link, "contexts", "_template")
		scope.subject = evaluator.NewExpressionEvaluator(config.NewMockConfigHandler(), link, templateRoot)

		// When the helpers read a template file through the symlink
		// Then they return its content
		assertReads(t, scope, "../data.yaml", filepath.Join(templateRoot, "facets", "test.yaml"), "template")
	})

	t.Run("ReadsTemplateDataKeyForAParentPathWithoutAFacet", func(t *testing.T) {
		// Given template data and an expression that no longer knows its facet
		scope := setupFileScope(t)
		scope.subject.SetTemplateData(map[string][]byte{"data.yaml": []byte("from: memory")})

		// When yaml() gets a parent path
		result, err := scope.subject.Evaluate(`${yaml("../data.yaml").from}`, "", nil, false)

		// Then it returns the template data
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != "memory" {
			t.Errorf("Expected 'memory', got %v", result)
		}
	})

	t.Run("KeepsInlineContentThatLooksLikeAPath", func(t *testing.T) {
		// Given inline values that name no file
		scope := setupFileScope(t)

		// When yamlString() and yaml() get them
		text, textErr := scope.subject.Evaluate(`${yamlString("/no/such/file", {})}`, scope.facet, nil, false)
		value, valueErr := scope.subject.Evaluate(`${yaml("path: /no/such/file").path}`, scope.facet, nil, false)

		// Then they treat the values as content
		if textErr != nil || valueErr != nil {
			t.Fatalf("Expected no errors, got: %v and %v", textErr, valueErr)
		}
		if text != "/no/such/file" || value != "/no/such/file" {
			t.Errorf("Expected the inline content, got %v and %v", text, value)
		}
	})
}
