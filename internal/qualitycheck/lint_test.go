package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// =============================================================================
// Test Setup
// =============================================================================

// lintFinding is a function that breaks the forbidigo rule of the lint configuration.
const lintFinding = `package fixture

import "errors"

func Fail() error { return errors.New("failed") }
`

func runLint(t *testing.T, config string) (string, error) {
	t.Helper()
	root := setupModule(t, map[string]string{
		lintConfigPath:           config,
		"pkg/fixture/fixture.go": lintFinding,
	})
	aquaConfig, err := filepath.Abs("../../aqua.yaml")
	if err != nil {
		t.Fatalf("Failed to resolve aqua.yaml: %v", err)
	}
	cmd := exec.Command("golangci-lint", "run")
	cmd.Env = append(os.Environ(), "AQUA_GLOBAL_CONFIG="+aquaConfig)
	cmd.Dir = root
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// =============================================================================
// Test Lint Configuration
// =============================================================================

func TestLintConfiguration(t *testing.T) {
	if _, err := exec.LookPath("golangci-lint"); err != nil {
		t.Skip("golangci-lint is not installed")
	}
	data, err := os.ReadFile("../../" + lintConfigPath)
	if err != nil {
		t.Fatalf("Failed to read the lint configuration: %v", err)
	}
	entry := "    rules:\n      - {path: '^pkg/fixture/[^/]+\\.go$', text: '.'}\n"
	excluded := strings.Replace(string(data), "    rules:\n      - {path: '_test", entry+"      - {path: '_test", 1)

	t.Run("ReportsAPackageWithNoExclusion", func(t *testing.T) {
		// Given the lint configuration of the repository

		// When golangci-lint checks a package that has no exclusion
		output, err := runLint(t, string(data))

		// Then it reports the finding
		if err == nil || !strings.Contains(output, "forbidigo") {
			t.Errorf("expected a forbidigo finding, got error %v and output %q", err, output)
		}
	})

	t.Run("SkipsThePackageWhenItIsExcluded", func(t *testing.T) {
		// Given the same configuration with an exclusion for the package
		if excluded == string(data) {
			t.Fatal("Failed to add the exclusion to the lint configuration")
		}

		// When golangci-lint checks the package
		output, err := runLint(t, excluded)

		// Then there is no finding
		if err != nil {
			t.Errorf("expected no findings, got %v and output %q", err, output)
		}
	})
}
