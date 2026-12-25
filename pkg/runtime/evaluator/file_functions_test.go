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

// fileScope is a project on disk with a facet in its template root and a directory outside it.
type fileScope struct {
	subject      evaluator.ExpressionEvaluator
	projectRoot  string
	templateRoot string
	outside      string
	facet        string
}

// setupFileScope writes one file in each of the template root, the project root, and the outside directory.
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

// writeScopeFile writes content to path and creates the parent directories.
func writeScopeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// symlinkOrSkip creates a symlink, and skips the test on a host that does not permit symlinks.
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

func TestExpressionEvaluator_Evaluate_FileScope(t *testing.T) {
	t.Parallel()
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
		t.Parallel()
		// Given a file outside the roots
		scope := setupFileScope(t)

		// When each helper gets its absolute path
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, filepath.Join(scope.outside, "secret.yaml"), scope.facet)
		}
	})

	t.Run("RefusesAbsolutePathInsideTheProject", func(t *testing.T) {
		t.Parallel()
		// Given a file in the project root
		scope := setupFileScope(t)

		// When each helper gets its absolute path
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, filepath.Join(scope.projectRoot, "project.yaml"), scope.facet)
		}
	})

	t.Run("RefusesNetworkPathWithoutAFileSystemCall", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
		// Given a relative path from the facet to a file outside the roots
		scope := setupFileScope(t)

		// When each helper gets that path
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, "../../../../outside/secret.yaml", scope.facet)
		}
	})

	t.Run("RefusesParentPathWithoutAFacet", func(t *testing.T) {
		t.Parallel()
		// Given a relative path from the project root to a file outside the roots
		scope := setupFileScope(t)

		// When each helper gets that path with no facet
		// Then each helper returns an error
		for _, helper := range helperNames {
			assertRefused(t, scope, helper, "../outside/secret.yaml", "")
		}
	})

	t.Run("RefusesSymlinkThatLeavesTheRoots", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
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

	t.Run("ReadsTemplateRelativePath", func(t *testing.T) {
		t.Parallel()
		// Given a file in the template root
		scope := setupFileScope(t)

		// When the helpers read it relative to the facet
		// Then they return its content
		assertReads(t, scope, "../data.yaml", scope.facet, "template")
	})

	t.Run("ReadsProjectRelativePath", func(t *testing.T) {
		t.Parallel()
		// Given a file in the project root
		scope := setupFileScope(t)

		// When the helpers read it from the facet and from no facet
		// Then they return its content
		assertReads(t, scope, "../../../project.yaml", scope.facet, "project")
		assertReads(t, scope, "project.yaml", "", "project")
	})

	t.Run("ReadsThroughARootThatIsASymlink", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
