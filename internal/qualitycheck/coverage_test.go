package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// =============================================================================
// Test Setup
// =============================================================================

// blackBoxModule has a package whose black-box test covers half of its statements.
// Its white-box test covers the other half, and export_test.go gives the black-box test a helper.
func blackBoxModule(floor string) map[string]string {
	return map[string]string{
		floorConfigPath: "floors:\n  # pkg/fixture\n  pkg/fixture: " + floor + "\n",
		"pkg/fixture/fixture.go": `package fixture

func Public() int { return 1 }

func hidden() int { return 2 }
`,
		"pkg/fixture/export_test.go": "package fixture\n\nvar Exported = Public\n",
		"pkg/fixture/private_test.go": `package fixture

import "testing"

func TestHidden(t *testing.T) { hidden() }
`,
		"pkg/fixture/public_test.go": `package fixture_test

import (
	"testing"

	"example.com/fixture/pkg/fixture"
)

func TestPublic(t *testing.T) { fixture.Exported() }
`,
		"cmd/tool/main.go": "package main\n\nfunc main() {}\n",
	}
}

func runCoverageCommand(t *testing.T, root string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runCoverage(NewShims(), root, &out)
	return out.String(), err
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestCoverageChecker_Check(t *testing.T) {
	t.Run("CountsOnlyTheBlackBoxTests", func(t *testing.T) {
		// Given a floor that the white-box test would be necessary to reach
		root := setupModule(t, blackBoxModule("80"))

		// When coverage is checked
		out, err := runCoverageCommand(t, root)

		// Then the package is below its floor and the main package is not listed
		if err == nil || !strings.Contains(out, "pkg/fixture: 50.0% is below the floor of 80%") {
			t.Errorf("expected a floor finding, got error %v and output %q", err, out)
		}
		if strings.Contains(out, "cmd/tool") {
			t.Errorf("expected no result for package main, got %q", out)
		}
	})

	t.Run("PassesAtTheFloor", func(t *testing.T) {
		// Given a floor that the black-box test reaches
		root := setupModule(t, blackBoxModule("50"))

		// When coverage is checked
		out, err := runCoverageCommand(t, root)

		// Then there is no finding
		if err != nil {
			t.Errorf("expected no error, got %v and output %q", err, out)
		}
	})

	t.Run("PassesAPackageWithNoStatementsAndNoTests", func(t *testing.T) {
		// Given a package that declares only a type and has no test file
		files := blackBoxModule("0")
		files["pkg/types/types.go"] = "package types\n\ntype Value struct{}\n"
		root := setupModule(t, files)

		// When coverage is checked
		out, err := runCoverageCommand(t, root)

		// Then the default floor is met
		if err != nil || !strings.Contains(out, "pkg/types: 100.0%, floor 80%") {
			t.Errorf("expected full coverage, got error %v and output %q", err, out)
		}
	})

	t.Run("AppliesTheDefaultFloorToAPackageWithNoEntry", func(t *testing.T) {
		// Given a floor file with no entry
		files := blackBoxModule("0")
		files[floorConfigPath] = "floors: {}\n"
		root := setupModule(t, files)

		// When coverage is checked
		out, err := runCoverageCommand(t, root)

		// Then the floor is 80
		if err == nil || !strings.Contains(out, "below the floor of 80%") {
			t.Errorf("expected the default floor, got error %v and output %q", err, out)
		}
	})

	t.Run("FailsATestThatNeedsAWhiteBoxFileOnlyAboveFloorZero", func(t *testing.T) {
		for floor, wantError := range map[string]bool{"0": false, "50": true} {
			// Given a black-box test that uses a symbol from a white-box file
			files := blackBoxModule(floor)
			delete(files, "pkg/fixture/export_test.go")
			files["pkg/fixture/private_test.go"] += "\nvar Exported = Public\n"
			root := setupModule(t, files)

			// When coverage is checked
			out, err := runCoverageCommand(t, root)

			// Then only a floor above zero fails
			if (err != nil) != wantError || !strings.Contains(out, "tests fail without the white-box files") {
				t.Errorf("floor %s: unexpected error %v and output %q", floor, err, out)
			}
		}
	})

	t.Run("FailsWhenTheModuleCannotBeListed", func(t *testing.T) {
		// Given a floor file in a directory that has no module
		shims := NewShims()
		shims.ReadFile = func(string) ([]byte, error) { return []byte("floors: {}\n"), nil }

		// When coverage is checked
		_, err := NewCoverageChecker(shims, t.TempDir()).Check()

		// Then it fails
		if err == nil {
			t.Error("expected an error")
		}
	})
}

func TestShims_RunGo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fixture\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatalf("writing go.mod: %v", err)
	}

	t.Run("OmitsStandardError", func(t *testing.T) {
		// Given a pattern that makes go list print a warning and succeed
		shims := NewShims()

		// When RunGo runs
		output, err := shims.RunGo(dir, "list", "./...")

		// Then the output does not hold the warning
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(output) != 0 {
			t.Errorf("expected no output, got %q", output)
		}
	})

	t.Run("ReturnsStandardErrorWithTheError", func(t *testing.T) {
		// Given a directory that does not exist in the module
		shims := NewShims()

		// When RunGo runs
		_, err := shims.RunGo(dir, "list", "./missing")

		// Then the error holds the message of the go command
		if err == nil || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("expected an error that names the directory, got %v", err)
		}
	})
}
