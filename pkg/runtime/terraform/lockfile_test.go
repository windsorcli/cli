package terraform_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestIsBlueprintComponent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		component *blueprintv1alpha1.TerraformComponent
		want      bool
	}{
		{"Nil", nil, false},
		{"NoSource", &blueprintv1alpha1.TerraformComponent{Path: "a"}, false},
		{"UserSource", &blueprintv1alpha1.TerraformComponent{Source: "user"}, false},
		{"TemplateSource", &blueprintv1alpha1.TerraformComponent{Source: "template"}, false},
		{"RelativeSource", &blueprintv1alpha1.TerraformComponent{Source: "../modules/a"}, false},
		{"AbsoluteSource", &blueprintv1alpha1.TerraformComponent{Source: "/modules/a"}, false},
		{"WindowsRelativeSource", &blueprintv1alpha1.TerraformComponent{Source: `..\modules\a`}, false},
		{"NamedSource", &blueprintv1alpha1.TerraformComponent{Source: "core"}, true},
		{"GitSource", &blueprintv1alpha1.TerraformComponent{Source: "git::https://example.com/core.git"}, true},
		{"OCISource", &blueprintv1alpha1.TerraformComponent{Source: "oci://ghcr.io/windsorcli/core:v1"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Given a component
			component := tt.component

			// When the component is classified
			got := terraform.IsBlueprintComponent(component)

			// Then the result matches the source kind
			if got != tt.want {
				t.Errorf("Expected %v, got %v", tt.want, got)
			}
		})
	}
}

func TestUsesModuleLock(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		component *blueprintv1alpha1.TerraformComponent
		command   string
		want      bool
	}{
		{"BlueprintUnderTerraform", &blueprintv1alpha1.TerraformComponent{Source: "core"}, "terraform", true},
		{"BlueprintUnderOpenTofu", &blueprintv1alpha1.TerraformComponent{Source: "core"}, "tofu", false},
		{"UserModuleUnderTerraform", &blueprintv1alpha1.TerraformComponent{Path: "a"}, "terraform", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Given a component and a terraform command
			component := tt.component

			// When the lock file check is decided
			got := terraform.UsesModuleLock(component, tt.command)

			// Then the result matches the source and the command
			if got != tt.want {
				t.Errorf("Expected %v, got %v", tt.want, got)
			}
		})
	}
}

func TestDownloadedModuleDir(t *testing.T) {
	t.Parallel()
	t.Run("ResolvesARelativeDirectoryFromTheBaseDir", func(t *testing.T) {
		t.Parallel()
		// Given a modules.json with a relative directory for the main module
		dataDir := t.TempDir()
		writeTestFile(t, filepath.Join(dataDir, "modules", "modules.json"), `{"Modules":[{"Key":"","Dir":"."},{"Key":"main","Dir":".terraform/modules/main"}]}`)

		// When the module directory is read
		dir, err := terraform.DownloadedModuleDir(shims.NewShims(), dataDir, "/wrapper")

		// Then the directory is joined to the base directory
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if want := filepath.Join("/wrapper", ".terraform", "modules", "main"); dir != want {
			t.Errorf("Expected %s, got %s", want, dir)
		}
	})

	t.Run("ReturnsEmptyWhenTheMainModuleIsAbsent", func(t *testing.T) {
		t.Parallel()
		// Given a modules.json with no main module
		dataDir := t.TempDir()
		writeTestFile(t, filepath.Join(dataDir, "modules", "modules.json"), `{"Modules":[{"Key":"","Dir":"."}]}`)

		// When the module directory is read
		dir, err := terraform.DownloadedModuleDir(shims.NewShims(), dataDir, "/wrapper")

		// Then an empty directory is returned
		if err != nil || dir != "" {
			t.Errorf("Expected an empty directory and no error, got %q, %v", dir, err)
		}
	})

	t.Run("ReturnsErrorForInvalidJson", func(t *testing.T) {
		t.Parallel()
		// Given a modules.json that is not JSON
		dataDir := t.TempDir()
		writeTestFile(t, filepath.Join(dataDir, "modules", "modules.json"), "not json")

		// When the module directory is read
		_, err := terraform.DownloadedModuleDir(shims.NewShims(), dataDir, "/wrapper")

		// Then an error is returned
		if err == nil {
			t.Error("Expected an error for invalid JSON")
		}
	})
}

func TestSyncModuleLock(t *testing.T) {
	t.Parallel()
	blueprint := &blueprintv1alpha1.TerraformComponent{Path: "cluster", Source: "core"}
	user := &blueprintv1alpha1.TerraformComponent{Path: "cluster", Source: "../modules/cluster"}

	t.Run("CopiesTheLockOfADownloadedModule", func(t *testing.T) {
		t.Parallel()
		// Given a wrapper with a remote module that terraform get downloaded with a lock file
		wrapperDir, dataDir := t.TempDir(), t.TempDir()
		writeTestFile(t, filepath.Join(wrapperDir, "main.tf"), `module "main" { source = "git::https://example.com/core.git//terraform/cluster?ref=v1" }`)
		moduleDir := filepath.Join(dataDir, "modules", "main")
		writeTestFile(t, filepath.Join(dataDir, "modules", "modules.json"), `{"Modules":[{"Key":"main","Dir":"`+filepath.ToSlash(moduleDir)+`"}]}`)
		writeTestFile(t, filepath.Join(moduleDir, terraform.LockFileName), "module lock")
		writeTestFile(t, filepath.Join(wrapperDir, terraform.LockFileName), "stale lock")

		// When the module lock is synced
		dir, err := terraform.SyncModuleLock(shims.NewShims(), blueprint, wrapperDir, dataDir)

		// Then the module lock replaces the wrapper lock
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if dir != moduleDir {
			t.Errorf("Expected %s, got %s", moduleDir, dir)
		}
		if got := readTestFile(t, filepath.Join(wrapperDir, terraform.LockFileName)); got != "module lock" {
			t.Errorf("Expected the module lock, got %q", got)
		}
	})

	t.Run("CopiesTheLockOfALocalModule", func(t *testing.T) {
		t.Parallel()
		// Given a wrapper with a local module that has a lock file
		root := t.TempDir()
		wrapperDir := filepath.Join(root, "wrapper")
		writeTestFile(t, filepath.Join(wrapperDir, "main.tf"), `module "main" { source = "../module" }`)
		writeTestFile(t, filepath.Join(root, "module", terraform.LockFileName), "module lock")

		// When the module lock is synced
		_, err := terraform.SyncModuleLock(shims.NewShims(), user, wrapperDir, t.TempDir())

		// Then the wrapper gets the module lock
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := readTestFile(t, filepath.Join(wrapperDir, terraform.LockFileName)); got != "module lock" {
			t.Errorf("Expected the module lock, got %q", got)
		}
	})

	t.Run("FailsWhenABlueprintModuleHasNoLock", func(t *testing.T) {
		t.Parallel()
		// Given a wrapper with a local blueprint module that has no lock file
		root := t.TempDir()
		wrapperDir := filepath.Join(root, "wrapper")
		writeTestFile(t, filepath.Join(wrapperDir, "main.tf"), `module "main" { source = "../module" }`)
		writeTestFile(t, filepath.Join(root, "module", "main.tf"), "")

		// When the module lock is synced
		_, err := terraform.SyncModuleLock(shims.NewShims(), blueprint, wrapperDir, t.TempDir())

		// Then the error tells the operator to move to a newer blueprint
		if err == nil || !strings.Contains(err.Error(), "has no "+terraform.LockFileName) {
			t.Fatalf("Expected a missing lock error, got %v", err)
		}
	})

	t.Run("KeepsTheWrapperLockOfAUserModuleWithNoLock", func(t *testing.T) {
		t.Parallel()
		// Given a wrapper lock and a local user module with no lock file
		root := t.TempDir()
		wrapperDir := filepath.Join(root, "wrapper")
		writeTestFile(t, filepath.Join(wrapperDir, "main.tf"), `module "main" { source = "../module" }`)
		writeTestFile(t, filepath.Join(wrapperDir, terraform.LockFileName), "wrapper lock")
		writeTestFile(t, filepath.Join(root, "module", "main.tf"), "")

		// When the module lock is synced
		dir, err := terraform.SyncModuleLock(shims.NewShims(), user, wrapperDir, t.TempDir())

		// Then nothing is copied and the wrapper lock stays
		if err != nil || dir != "" {
			t.Fatalf("Expected no copy and no error, got %q, %v", dir, err)
		}
		if got := readTestFile(t, filepath.Join(wrapperDir, terraform.LockFileName)); got != "wrapper lock" {
			t.Errorf("Expected the wrapper lock, got %q", got)
		}
	})

	t.Run("SkipsAWrapperWithNoMainTf", func(t *testing.T) {
		t.Parallel()
		// Given a wrapper directory with no main.tf
		wrapperDir := t.TempDir()

		// When the module lock is synced
		dir, err := terraform.SyncModuleLock(shims.NewShims(), blueprint, wrapperDir, t.TempDir())

		// Then nothing is copied
		if err != nil || dir != "" {
			t.Errorf("Expected no copy and no error, got %q, %v", dir, err)
		}
	})

	t.Run("FailsWhenTheRemoteModuleIsNotDownloaded", func(t *testing.T) {
		t.Parallel()
		// Given a wrapper with a remote module and no modules.json
		wrapperDir := t.TempDir()
		writeTestFile(t, filepath.Join(wrapperDir, "main.tf"), `module "main" { source = "git::https://example.com/core.git//terraform/cluster?ref=v1" }`)

		// When the module lock is synced
		_, err := terraform.SyncModuleLock(shims.NewShims(), blueprint, wrapperDir, t.TempDir())

		// Then the error says that the module is not downloaded
		if err == nil || !strings.Contains(err.Error(), "is not downloaded") {
			t.Fatalf("Expected a not downloaded error, got %v", err)
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

// writeTestFile writes content to path and creates its parent directories.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

// readTestFile returns the content of path.
func readTestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
