package terraform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/tools"
)

// =============================================================================
// Test Setup
// =============================================================================

// lockFixture is a wrapper directory and a module directory on disk for one component.
type lockFixture struct {
	stack     *TerraformStack
	mocks     *TerraformTestMocks
	component *blueprintv1alpha1.TerraformComponent
	moduleDir string
	tfDataDir string
	initCalls int
}

// setupLockFixture creates a wrapper whose module "main" block points to mainSource.
// A relative mainSource resolves to moduleDir. Any other source resolves through modules.json.
func setupLockFixture(t *testing.T, source, mainSource string) *lockFixture {
	t.Helper()
	mocks := setupWindsorStackMocks(t)
	stack := NewStack(mocks.Runtime).(*TerraformStack)
	stack.shims = mocks.Shims
	mocks.Shims.ReadFile = os.ReadFile
	mocks.Shims.WriteFile = os.WriteFile

	root := t.TempDir()
	f := &lockFixture{
		stack:     stack,
		mocks:     mocks,
		component: &blueprintv1alpha1.TerraformComponent{Path: "cluster", Source: source, FullPath: filepath.Join(root, "wrapper")},
		moduleDir: filepath.Join(root, "module"),
		tfDataDir: filepath.Join(root, "data"),
	}
	for _, dir := range []string{f.component.FullPath, f.moduleDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if mainSource != "" {
		writeTestFile(t, filepath.Join(f.component.FullPath, "main.tf"), fmt.Sprintf("module \"main\" {\n  source = %q\n}\n", mainSource))
	}
	mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
		f.initCalls++
		return "", nil
	}
	return f
}

// init runs execTerraformInit for the fixture component.
func (f *lockFixture) init(ctx context.Context) error {
	return f.stack.execTerraformInit(ctx, f.component, map[string]string{"TF_DATA_DIR": f.tfDataDir}, nil, defaultInitFlags, nil)
}

// wrapperLock returns the content of the wrapper lock file, or "" when it does not exist.
func (f *lockFixture) wrapperLock(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(f.component.FullPath, ".terraform.lock.hcl"))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// writeTestFile writes content to path.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// =============================================================================
// Test Private Methods
// =============================================================================

func TestStack_execTerraformInitProviderLock(t *testing.T) {
	checksumOutput := "Error: Failed to install provider\n\nError while installing hashicorp/aws v6.0.0: the local package for\nregistry.terraform.io/hashicorp/aws 6.0.0 doesn't match any of the checksums\npreviously recorded in the dependency lock file"
	staleOutput := "Error: Failed to query available provider packages\n\nlocked provider registry.terraform.io/hashicorp/aws 6.47.0 does not match configured version constraint 6.57.1; must use terraform init -upgrade to allow selection of new versions"

	t.Run("ReplacesStaleWrapperLockWithModuleLock", func(t *testing.T) {
		// Given a blueprint module lock and an older wrapper lock
		f := setupLockFixture(t, "core", "../module")
		writeTestFile(t, filepath.Join(f.moduleDir, ".terraform.lock.hcl"), "module lock")
		writeTestFile(t, filepath.Join(f.component.FullPath, ".terraform.lock.hcl"), "stale lock")

		// When init runs
		err := f.init(context.Background())

		// Then the wrapper holds the module lock before init
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := f.wrapperLock(t); got != "module lock" {
			t.Errorf("Expected the wrapper lock to be the module lock, got %q", got)
		}
		if f.initCalls != 1 {
			t.Errorf("Expected one init call, got %d", f.initCalls)
		}
	})

	t.Run("CopiesRemoteModuleLockFromModulesJson", func(t *testing.T) {
		// Given a remote module that modules.json places in moduleDir
		f := setupLockFixture(t, "core", "git::https://example.com/core.git//terraform/cluster?ref=v1")
		writeTestFile(t, filepath.Join(f.moduleDir, ".terraform.lock.hcl"), "remote lock")
		writeTestFile(t, filepath.Join(f.tfDataDir, "modules", "modules.json"), fmt.Sprintf(`{"Modules":[{"Key":"main","Dir":%q}]}`, f.moduleDir))

		// When init runs
		err := f.init(context.Background())

		// Then the wrapper holds the remote module lock
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := f.wrapperLock(t); got != "remote lock" {
			t.Errorf("Expected the wrapper lock to be the remote module lock, got %q", got)
		}
	})

	t.Run("ReturnsErrorWhenRemoteModuleIsNotDownloaded", func(t *testing.T) {
		// Given a remote module with no modules.json
		f := setupLockFixture(t, "core", "git::https://example.com/core.git//terraform/cluster?ref=v1")

		// When init runs
		err := f.init(context.Background())

		// Then init does not run and the error asks to run windsor init
		if err == nil || !strings.Contains(err.Error(), "is not downloaded") {
			t.Fatalf("Expected a not downloaded error, got %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "windsor init") {
			t.Errorf("Expected a windsor init remediation, got %v", err)
		}
		if f.initCalls != 0 {
			t.Errorf("Expected no init call, got %d", f.initCalls)
		}
	})

	t.Run("ReturnsErrorWhenBlueprintModuleHasNoLock", func(t *testing.T) {
		// Given a blueprint module with no lock file
		f := setupLockFixture(t, "core", "../module")

		// When init runs
		err := f.init(context.Background())

		// Then init does not run and the error names the component and the source
		if err == nil || !strings.Contains(err.Error(), `component "cluster" from core has no .terraform.lock.hcl`) {
			t.Fatalf("Expected a missing lock error, got %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "newer version") {
			t.Errorf("Expected a newer blueprint version remediation, got %v", err)
		}
		if f.initCalls != 0 {
			t.Errorf("Expected no init call, got %d", f.initCalls)
		}
	})

	t.Run("KeepsWrapperLockWhenUserModuleHasNoLock", func(t *testing.T) {
		// Given a template module with no lock file and a wrapper lock from the last run
		f := setupLockFixture(t, "template", "../module")
		writeTestFile(t, filepath.Join(f.component.FullPath, ".terraform.lock.hcl"), "wrapper lock")

		// When init runs
		err := f.init(context.Background())

		// Then init runs with the wrapper lock unchanged
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := f.wrapperLock(t); got != "wrapper lock" {
			t.Errorf("Expected the wrapper lock to stay, got %q", got)
		}
		if f.initCalls != 1 {
			t.Errorf("Expected one init call, got %d", f.initCalls)
		}
	})

	t.Run("CopiesUserModuleLockWhenOneExists", func(t *testing.T) {
		// Given a template module with its own lock file
		f := setupLockFixture(t, "template", "../module")
		writeTestFile(t, filepath.Join(f.moduleDir, ".terraform.lock.hcl"), "template lock")

		// When init runs
		err := f.init(context.Background())

		// Then the wrapper holds the template lock
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := f.wrapperLock(t); got != "template lock" {
			t.Errorf("Expected the wrapper lock to be the template lock, got %q", got)
		}
	})

	t.Run("SkipsWhenWrapperHasNoMainTf", func(t *testing.T) {
		// Given a blueprint component whose wrapper has no main.tf
		f := setupLockFixture(t, "core", "")

		// When init runs
		err := f.init(context.Background())

		// Then init runs and no lock is copied
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.wrapperLock(t) != "" {
			t.Error("Expected no wrapper lock")
		}
		if f.initCalls != 1 {
			t.Errorf("Expected one init call, got %d", f.initCalls)
		}
	})

	t.Run("ReturnsProviderChecksumErrorOnHashMismatch", func(t *testing.T) {
		// Given a blueprint module lock and an init that reports a checksum mismatch
		f := setupLockFixture(t, "core", "../module")
		writeTestFile(t, filepath.Join(f.moduleDir, ".terraform.lock.hcl"), "module lock")
		f.mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			return "", errors.New(checksumOutput)
		}

		// When init runs
		err := f.init(context.Background())

		// Then a typed checksum error names the component and the source
		var checksumErr *ProviderChecksumError
		if !errors.As(err, &checksumErr) {
			t.Fatalf("Expected a ProviderChecksumError, got %v", err)
		}
		if checksumErr.ComponentID != "cluster" || checksumErr.Source != "core" {
			t.Errorf("Expected component cluster from core, got %q from %q", checksumErr.ComponentID, checksumErr.Source)
		}
		we := werror.Find(err)
		if we == nil || !strings.Contains(we.Remediation, "supply chain") {
			t.Fatalf("Expected a supply chain remediation, got %v", err)
		}
		if platform := runtime.GOOS + "_" + runtime.GOARCH; !strings.Contains(we.Remediation, "-platform="+platform) {
			t.Errorf("Expected the remediation to name the %s platform, got %q", platform, we.Remediation)
		}
	})

	t.Run("ReturnsNewerBlueprintErrorWhenBlueprintLockIsStale", func(t *testing.T) {
		// Given a blueprint module lock that does not agree with the module constraints
		f := setupLockFixture(t, "core", "../module")
		writeTestFile(t, filepath.Join(f.moduleDir, ".terraform.lock.hcl"), "module lock")
		f.mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			return "", errors.New(staleOutput)
		}

		// When init runs
		err := f.init(context.Background())

		// Then the error asks for a newer blueprint version and not for -upgrade
		we := werror.Find(err)
		if we == nil || we.Remediation != "Move the blueprint to a newer version." {
			t.Fatalf("Expected a newer blueprint version remediation, got %v", err)
		}
	})

	t.Run("HintsUpgradeInModuleDirWhenUserLockIsStale", func(t *testing.T) {
		// Given a template module lock that does not agree with the module constraints
		f := setupLockFixture(t, "template", "../module")
		writeTestFile(t, filepath.Join(f.moduleDir, ".terraform.lock.hcl"), "template lock")
		f.mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			return "", errors.New(staleOutput)
		}

		// When init runs
		err := f.init(context.Background())

		// Then the hint names the module directory that owns the lock
		we := werror.Find(err)
		if we == nil || !strings.Contains(we.Remediation, "terraform init -upgrade in that directory") || !strings.Contains(we.Remediation, f.moduleDir) {
			t.Fatalf("Expected an upgrade hint for %s, got %v", f.moduleDir, err)
		}
	})

	t.Run("WarnsOnceAndSkipsCopyUnderOpenTofu", func(t *testing.T) {
		// Given a blueprint module lock under OpenTofu
		f := setupLockFixture(t, "core", "../module")
		writeTestFile(t, filepath.Join(f.moduleDir, ".terraform.lock.hcl"), "module lock")
		f.mocks.Runtime.ToolsManager.(*tools.MockToolsManager).GetTerraformCommandFunc = func() string { return "tofu" }
		var warnings bytes.Buffer
		ctx := withWarnings(&warnings)

		// When init runs twice
		for range 2 {
			if err := f.init(ctx); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
		}

		// Then the lock is not copied and the warning appears once
		if f.wrapperLock(t) != "" {
			t.Error("Expected no wrapper lock under OpenTofu")
		}
		if n := strings.Count(warnings.String(), "OpenTofu"); n != 1 {
			t.Errorf("Expected one OpenTofu warning, got %d: %q", n, warnings.String())
		}
	})
}
