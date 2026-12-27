package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// =============================================================================
// Test Setup
// =============================================================================

// excludeFixture is a lint configuration that excludes the fixture package from all linters.
const excludeFixture = `linters:
  exclusions:
    rules:
      - {path: '_test\.go$', linters: [funlen]}
      # pkg/fixture
      - {path: '^pkg/fixture/[^/]+\.go$', text: '.'}
`

// brokenSource breaks each of the three source rules one time.
const brokenSource = `package fixture

// Run does one thing.
// Line two.
// Line three.
// Line four.
// Line five.
func Run() {
	// A comment in the body.
	_ = 1 //nolint:mnd // A directive is allowed.
	_ = 2 // #nosec G101 -- A directive is allowed.
}

var hook = func() {}

var other = Run

var name = "not a function"
`

func setupModule(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files["go.mod"] = "module example.com/fixture\n\ngo 1.24\n"
	if _, ok := files[lintConfigPath]; !ok {
		files[lintConfigPath] = "version: \"2\"\n"
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("Failed to create directory: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("Failed to write %s: %v", name, err)
		}
	}
	return root
}

func checkSource(t *testing.T, root string) []string {
	t.Helper()
	checker, err := NewSourceChecker(NewShims(), root)
	if err != nil {
		t.Fatalf("Failed to create checker: %v", err)
	}
	findings, err := checker.Check()
	if err != nil {
		t.Fatalf("Failed to check: %v", err)
	}
	return findings
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestSourceChecker_Check(t *testing.T) {
	t.Run("ReportsEachBrokenRule", func(t *testing.T) {
		// Given a package that breaks each rule
		root := setupModule(t, map[string]string{"pkg/fixture/fixture.go": brokenSource})

		// When the source is checked
		findings := checkSource(t, root)

		// Then each rule has its finding
		want := []string{
			"pkg/fixture/fixture.go:14: package variable hook has a function type, so put it on a shims struct",
			"pkg/fixture/fixture.go:16: package variable other has a function type, so put it on a shims struct",
			"pkg/fixture/fixture.go:8: header of Run has 5 lines, and the limit is 4",
			"pkg/fixture/fixture.go:9: comment in a function body, so move it to the function header",
		}
		if strings.Join(findings, "\n") != strings.Join(want, "\n") {
			t.Errorf("expected %v, got %v", want, findings)
		}
	})

	t.Run("SkipsAnExcludedPackage", func(t *testing.T) {
		// Given the same package and an exclusion for it
		root := setupModule(t, map[string]string{
			"pkg/fixture/fixture.go": brokenSource,
			lintConfigPath:           excludeFixture,
		})

		// When the source is checked
		findings := checkSource(t, root)

		// Then there is no finding
		if len(findings) != 0 {
			t.Errorf("expected no findings, got %v", findings)
		}
	})

	t.Run("KeepsBodyCommentsInTestFiles", func(t *testing.T) {
		// Given a test file with a comment in a function body
		root := setupModule(t, map[string]string{
			"pkg/fixture/fixture.go":      "package fixture\n",
			"pkg/fixture/fixture_test.go": "package fixture\n\nfunc helper() {\n\t// Given\n}\n",
		})

		// When the source is checked
		findings := checkSource(t, root)

		// Then there is no finding
		if len(findings) != 0 {
			t.Errorf("expected no findings, got %v", findings)
		}
	})

	t.Run("ReportsAFileForAnotherPlatform", func(t *testing.T) {
		// Given a file that builds only on plan9
		root := setupModule(t, map[string]string{
			"pkg/fixture/fixture.go": "package fixture\n",
			"pkg/fixture/x_plan9.go": "package fixture\n\nfunc x() {\n\t// Comment\n}\n",
		})

		// When the source is checked
		findings := checkSource(t, root)

		// Then the comment is reported
		if len(findings) != 1 || !strings.HasPrefix(findings[0], "pkg/fixture/x_plan9.go:4:") {
			t.Errorf("expected one finding in x_plan9.go, got %v", findings)
		}
	})

	t.Run("ReturnsTheLoadError", func(t *testing.T) {
		// Given shims whose package load fails
		shims := NewShims()
		shims.LoadPackages = func(*packages.Config, ...string) ([]*packages.Package, error) {
			return nil, errors.New("load failed")
		}
		checker, err := NewSourceChecker(shims, setupModule(t, map[string]string{}))
		if err != nil {
			t.Fatalf("Failed to create checker: %v", err)
		}

		// When the source is checked
		_, err = checker.Check()

		// Then the error names the cause
		if err == nil || !strings.Contains(err.Error(), "load failed") {
			t.Errorf("expected load error, got %v", err)
		}
	})
}

func TestNewSourceChecker(t *testing.T) {
	t.Run("FailsOnAnInvalidExclusion", func(t *testing.T) {
		// Given an exclusion that is not a regular expression
		config := "linters:\n  exclusions:\n    rules:\n      - {path: '(', text: '.'}\n"
		root := setupModule(t, map[string]string{lintConfigPath: config})

		// When the checker is created
		_, err := NewSourceChecker(NewShims(), root)

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "parsing exclusion") {
			t.Errorf("expected exclusion error, got %v", err)
		}
	})

	t.Run("FailsWithoutALintConfiguration", func(t *testing.T) {
		// Given an empty directory
		root := t.TempDir()

		// When the checker is created
		_, err := NewSourceChecker(NewShims(), root)

		// Then it fails
		if err == nil {
			t.Error("expected an error")
		}
	})
}

func TestRootCmd(t *testing.T) {
	t.Run("SourceWritesFindingsAndFails", func(t *testing.T) {
		// Given a package that breaks a rule
		root := setupModule(t, map[string]string{"pkg/fixture/fixture.go": brokenSource})
		var out bytes.Buffer
		cmd := newRootCmd(NewShims(), &out)
		cmd.SetArgs([]string{"source", "--root", root})

		// When the command runs
		err := cmd.Execute()

		// Then it writes the findings and fails
		if err == nil || !strings.Contains(out.String(), "header of Run") {
			t.Errorf("expected findings, got error %v and output %q", err, out.String())
		}
	})
}
