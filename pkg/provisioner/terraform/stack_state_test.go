package terraform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	terraformRuntime "github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestStack_MigrateState(t *testing.T) {
	setup := func(t *testing.T) (*TerraformStack, *TerraformTestMocks) {
		t.Helper()
		mocks := setupWindsorStackMocks(t)
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		return stack, mocks
	}

	t.Run("ReturnsErrorForNilBlueprint", func(t *testing.T) {
		stack, _ := setup(t)
		if _, err := stack.MigrateState(context.Background(), nil); err == nil {
			t.Fatal("Expected error for nil blueprint")
		}
	})

	t.Run("RunsInitWithMigrateStateForEachComponent", func(t *testing.T) {
		// Given a stack and a two-component blueprint
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()

		migrateStateInits := 0
		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" {
				for _, a := range args {
					if a == "-migrate-state" {
						migrateStateInits++
						break
					}
				}
			}
			return "", nil
		}

		// When MigrateState runs
		skipped, err := stack.MigrateState(context.Background(), blueprint)
		if err != nil {
			t.Fatalf("Expected MigrateState to succeed, got %v", err)
		}
		if len(skipped) != 0 {
			t.Errorf("Expected no skipped components when all dirs exist, got %v", skipped)
		}

		// Then terraform init -migrate-state fired once per component and no plan/apply ran.
		if migrateStateInits != 2 {
			t.Errorf("Expected 2 migrate-state inits (one per component), got %d", migrateStateInits)
		}
	})

	t.Run("DoesNotPassUpgradeFlag", func(t *testing.T) {
		// Given a shell that records whether any init carries -upgrade
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()

		var upgradeOnMigrateState bool
		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" && slices.Contains(args, "-upgrade") {
				upgradeOnMigrateState = true
			}
			return "", nil
		}

		// When MigrateState runs
		if _, err := stack.MigrateState(context.Background(), blueprint); err != nil {
			t.Fatalf("Expected MigrateState to succeed, got %v", err)
		}

		// Then no init call carried -upgrade
		if upgradeOnMigrateState {
			t.Error("Expected no init call to include -upgrade; state migration must not change providers")
		}
	})

	t.Run("ReturnsPartialSkippedListAlongsideError", func(t *testing.T) {
		// Given a two-component blueprint where the first component's directory is missing
		// (will be appended to skipped) and the second component's terraform init fails.
		// MigrateState must return BOTH: the skipped list so far AND the error, so a
		// caller (e.g. bootstrap) can render "skipped A, then B failed" in a single
		// diagnostic rather than losing the skip signal on the error path.
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()

		statCallsByPath := make(map[string]int)
		originalStat := mocks.Shims.Stat
		firstSeen := ""
		mocks.Shims.Stat = func(path string) (os.FileInfo, error) {
			// The MigrateState loop calls Stat once on component.FullPath per component.
			// Treat the first unique path seen as the "missing" one to get a skip; every
			// other path falls through to the default behavior so init can run against it.
			if strings.HasSuffix(path, "backend_override.tf") {
				return originalStat(path)
			}
			statCallsByPath[path]++
			if firstSeen == "" {
				firstSeen = path
			}
			if path == firstSeen {
				return nil, os.ErrNotExist
			}
			return originalStat(path)
		}

		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" {
				return "", fmt.Errorf("backend not reachable")
			}
			return "", nil
		}

		skipped, err := stack.MigrateState(context.Background(), blueprint)

		// Then the error from the second component surfaces AND the skip from the first
		// survives — callers that only looked at err previously would have silently lost
		// the fact that something upstream was already missing
		if err == nil {
			t.Fatal("Expected MigrateState to return an error")
		}
		if len(skipped) == 0 {
			t.Error("Expected skipped list to include the first component whose directory was missing")
		}
	})

	t.Run("ReturnsErrorWhenMigrationInitFails", func(t *testing.T) {
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()

		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" && slices.Contains(args, "-migrate-state") {
				return "", fmt.Errorf("backend not reachable")
			}
			return "", nil
		}

		_, err := stack.MigrateState(context.Background(), blueprint)
		if err == nil {
			t.Fatal("Expected MigrateState to return an error when init fails")
		}
		if !strings.Contains(err.Error(), "error running terraform init") {
			t.Errorf("Expected error to mention terraform init failure, got: %v", err)
		}
		if !strings.Contains(err.Error(), "backend not reachable") {
			t.Errorf("Expected error to wrap the underlying cause, got: %v", err)
		}
	})

	t.Run("HintsAtStaleProviderLockWithoutAddingUpgrade", func(t *testing.T) {
		// Given a component whose migrate-state init fails on a stale provider lock
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()

		var upgradeOnMigrateState bool
		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" && slices.Contains(args, "-migrate-state") {
				if slices.Contains(args, "-upgrade") {
					upgradeOnMigrateState = true
				}
				return "", fmt.Errorf("Error: Failed to query available provider packages\n\nCould not retrieve the list of available versions for provider hashicorp/aws: locked provider registry.terraform.io/hashicorp/aws 6.47.0 does not match configured version constraint 6.57.1; must use terraform init -upgrade to allow selection of new versions")
			}
			return "", nil
		}

		_, err := stack.MigrateState(context.Background(), blueprint)

		// Then the error carries the hint but the -migrate-state call never added -upgrade
		if err == nil {
			t.Fatal("Expected MigrateState to return an error")
		}
		we := werror.Find(err)
		if we == nil || (!strings.Contains(we.Remediation, "provider version outside the current constraint") && !strings.Contains(we.Remediation, "local terraform cache for this component is stale")) {
			t.Errorf("Expected a stale-provider-lock remediation, got: %v", err)
		}
		if upgradeOnMigrateState {
			t.Error("Expected the -migrate-state init call never to pass -upgrade, even when hinting at a stale lock")
		}
	})

	t.Run("SkipsComponentsWithMissingDirectoriesAndReportsThem", func(t *testing.T) {
		// Given a stat shim that reports every component directory as missing — the
		// blueprint may list components that were never applied (or were already
		// torn down manually), and MigrateState is called before destroy precisely
		// when some of that state may be absent. The skipped components must be
		// returned to the caller so bootstrap (which calls MigrateState after Up
		// has materialized all dirs) can treat a non-empty skip as an anomaly,
		// while pre-destroy migration can discard the list and proceed.
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()

		mocks.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		var initsSeen int
		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" {
				initsSeen++
			}
			return "", nil
		}

		// When MigrateState runs
		skipped, err := stack.MigrateState(context.Background(), blueprint)
		if err != nil {
			t.Fatalf("Expected no error when every component dir is missing, got %v", err)
		}

		// Then no terraform init was invoked — the missing components were skipped —
		// and both component IDs appear in the returned skip list.
		if initsSeen != 0 {
			t.Errorf("Expected 0 init invocations when all dirs are missing, got %d", initsSeen)
		}
		if len(skipped) != 2 {
			t.Fatalf("Expected 2 skipped component IDs, got %d: %v", len(skipped), skipped)
		}
	})
}

func TestStack_MigrateComponentState(t *testing.T) {
	setup := func(t *testing.T) (*TerraformStack, *TerraformTestMocks) {
		t.Helper()
		mocks := setupWindsorStackMocks(t)
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		return stack, mocks
	}

	t.Run("ReturnsErrorForNilBlueprint", func(t *testing.T) {
		stack, _ := setup(t)
		if err := stack.MigrateComponentState(nil, "backend"); err == nil {
			t.Fatal("Expected error for nil blueprint")
		}
	})

	t.Run("ReturnsErrorForEmptyComponentID", func(t *testing.T) {
		stack, _ := setup(t)
		if err := stack.MigrateComponentState(createTestBlueprint(), ""); err == nil {
			t.Fatal("Expected error for empty component ID")
		}
	})

	t.Run("ReturnsErrorWhenComponentNotFound", func(t *testing.T) {
		// Given a blueprint that does not declare the named component, the per-
		// component variant must fail loudly rather than silently no-op — the caller
		// (bootstrap) explicitly asked for a specific component to be migrated.
		stack, _ := setup(t)
		err := stack.MigrateComponentState(createTestBlueprint(), "nonexistent")
		if err == nil {
			t.Fatal("Expected error when component is not in the blueprint")
		}
		if !strings.Contains(err.Error(), "nonexistent") {
			t.Errorf("Expected error to name the missing component, got: %v", err)
		}
	})

	t.Run("RunsInitWithMigrateStateForOneComponent", func(t *testing.T) {
		// Given a two-component blueprint and a request to migrate only the second
		// component, exactly one terraform init -migrate-state must fire and only
		// against that component's directory.
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()
		targetID := blueprint.TerraformComponents[1].GetID()

		var migrateStateInits int
		var initChdirs []string
		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" && slices.Contains(args, "-migrate-state") {
				migrateStateInits++
				if strings.HasPrefix(args[0], "-chdir=") {
					initChdirs = append(initChdirs, strings.TrimPrefix(args[0], "-chdir="))
				}
			}
			return "", nil
		}

		if err := stack.MigrateComponentState(blueprint, targetID); err != nil {
			t.Fatalf("Expected MigrateComponentState to succeed, got %v", err)
		}
		if migrateStateInits != 1 {
			t.Errorf("Expected 1 migrate-state init for the targeted component, got %d", migrateStateInits)
		}
		// targetID is the blueprint Path (forward slashes) but FullPath runs through
		// filepath.FromSlash, so initChdirs[0] is OS-native (backslashes on Windows).
		// Normalize before substring matching so the assertion is portable.
		if len(initChdirs) != 1 || !strings.Contains(filepath.ToSlash(initChdirs[0]), targetID) {
			t.Errorf("Expected init to run against the targeted component dir, got %v", initChdirs)
		}
	})

	t.Run("ReturnsErrorWhenComponentDirectoryMissing", func(t *testing.T) {
		// Given the targeted component's directory is missing on disk, the per-
		// component variant treats this as an error (unlike MigrateState's bulk
		// loop, which collects skipped IDs). The single-component caller asked for
		// a specific migration and got nothing — silent skip would leave the caller
		// believing the migration succeeded.
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()
		targetID := blueprint.TerraformComponents[0].GetID()

		mocks.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		err := stack.MigrateComponentState(blueprint, targetID)
		if err == nil {
			t.Fatal("Expected error when component directory is missing")
		}
		if !strings.Contains(err.Error(), "does not exist") {
			t.Errorf("Expected error to mention missing directory, got %v", err)
		}
		if we := werror.Find(err); we == nil || we.Remediation == "" {
			t.Errorf("Expected a remediation for the missing directory, got %v", err)
		}
	})

	t.Run("ReturnsErrorWhenInitFails", func(t *testing.T) {
		stack, mocks := setup(t)
		blueprint := createTestBlueprint()
		targetID := blueprint.TerraformComponents[0].GetID()

		mocks.Shell.ExecSilentWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" && slices.Contains(args, "-migrate-state") {
				return "", fmt.Errorf("backend not reachable")
			}
			return "", nil
		}

		err := stack.MigrateComponentState(blueprint, targetID)
		if err == nil {
			t.Fatal("Expected error when terraform init fails")
		}
		if !strings.Contains(err.Error(), "backend not reachable") {
			t.Errorf("Expected error to wrap the underlying cause, got %v", err)
		}
	})
}

func TestStack_ListLocalStateComponentIDs(t *testing.T) {
	setup := func(t *testing.T) (*TerraformStack, *TerraformTestMocks) {
		t.Helper()
		mocks := setupWindsorStackMocks(t)
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		return stack, mocks
	}

	t.Run("DelegatesToTerraformProvider", func(t *testing.T) {
		// Given a stack whose TerraformProvider reports two componentIDs with local state
		stack, mocks := setup(t)
		mocks.Runtime.TerraformProvider = &terraformRuntime.MockTerraformProvider{
			ListLocalStateComponentIDsFunc: func() ([]string, error) {
				return []string{"network", "crossplane-identity-gcp"}, nil
			},
		}

		// When listing local state componentIDs
		ids, err := stack.ListLocalStateComponentIDs()

		// Then the TerraformProvider's own list is returned unchanged
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(ids) != 2 || ids[0] != "network" || ids[1] != "crossplane-identity-gcp" {
			t.Errorf("Expected the provider's componentIDs, got %v", ids)
		}
	})

	t.Run("PropagatesProviderError", func(t *testing.T) {
		stack, mocks := setup(t)
		mocks.Runtime.TerraformProvider = &terraformRuntime.MockTerraformProvider{
			ListLocalStateComponentIDsFunc: func() ([]string, error) {
				return nil, fmt.Errorf("scratch path error")
			},
		}

		_, err := stack.ListLocalStateComponentIDs()
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
	})
}

func TestStack_LocalStateSnapshot(t *testing.T) {
	setup := func(t *testing.T, readFile func(string) ([]byte, error)) *TerraformStack {
		t.Helper()
		mocks := setupWindsorStackMocks(t)
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		mocks.Runtime.TerraformProvider = &terraformRuntime.MockTerraformProvider{
			GetStatePathFunc: func(id string) (string, error) { return "/scratch/.tfstate/" + id + "/terraform.tfstate", nil },
		}
		mocks.Shims.ReadFile = readFile
		return stack
	}

	t.Run("ReadsLineageSerialAndResourceCount", func(t *testing.T) {
		// Given a local state file with two resources
		stack := setup(t, func(string) ([]byte, error) {
			return []byte(`{"lineage":"abc","serial":7,"resources":[{},{}]}`), nil
		})

		// When LocalStateSnapshot is called
		snapshot, err := stack.LocalStateSnapshot("cni")

		// Then it returns the identity and size of the state
		if err != nil || snapshot == nil || snapshot.Lineage != "abc" || snapshot.Serial != 7 || snapshot.Resources != 2 || snapshot.Digest == "" {
			t.Errorf("Expected lineage abc, serial 7, 2 resources, got %+v, %v", snapshot, err)
		}
	})

	t.Run("ReturnsNilWhenTheFileDoesNotExist", func(t *testing.T) {
		// Given no local state file
		stack := setup(t, func(string) ([]byte, error) { return nil, os.ErrNotExist })

		// When LocalStateSnapshot is called
		snapshot, err := stack.LocalStateSnapshot("cni")

		// Then it returns nil and no error
		if err != nil || snapshot != nil {
			t.Errorf("Expected nil and no error, got %+v, %v", snapshot, err)
		}
	})

	t.Run("ReturnsAnErrorForAFileThatDoesNotParse", func(t *testing.T) {
		// Given a local state file that is not JSON
		stack := setup(t, func(string) ([]byte, error) { return []byte("not json"), nil })

		// When LocalStateSnapshot is called
		_, err := stack.LocalStateSnapshot("cni")

		// Then it returns a parse error
		if err == nil || !strings.Contains(err.Error(), "error parsing local state file") {
			t.Errorf("Expected a parse error, got %v", err)
		}
	})
}

func TestStack_StateSnapshot(t *testing.T) {
	setup := func(t *testing.T, pull func() (string, error)) (*TerraformStack, *[]string) {
		t.Helper()
		mocks := setupWindsorStackMocks(t)
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		var commands []string
		mocks.Shell.ExecSilentWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
			if len(args) > 1 {
				commands = append(commands, args[1])
			}
			return "", nil
		}
		mocks.Shell.ExecCaptureWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
			commands = append(commands, strings.Join(args[1:], " "))
			return pull()
		}
		return stack, &commands
	}

	t.Run("InitsThenPullsTheState", func(t *testing.T) {
		// Given a backend that holds state with one resource
		stack, commands := setup(t, func() (string, error) {
			return `{"lineage":"abc","serial":3,"resources":[{}]}`, nil
		})

		// When StateSnapshot is called
		snapshot, err := stack.StateSnapshot(createTestBlueprint(), "remote/path")

		// Then it runs init, then state pull, and returns the snapshot
		if err != nil || snapshot == nil || snapshot.Lineage != "abc" || snapshot.Serial != 3 || snapshot.Resources != 1 || snapshot.Digest == "" {
			t.Fatalf("Expected lineage abc, serial 3, 1 resource, got %+v, %v", snapshot, err)
		}
		if !slices.Equal(*commands, []string{"init", "state pull"}) {
			t.Errorf("Expected init then state pull, got %v", *commands)
		}
	})

	t.Run("ReturnsNilWhenTheBackendHoldsNoState", func(t *testing.T) {
		// Given a backend with no state for the component
		stack, _ := setup(t, func() (string, error) { return "\n", nil })

		// When StateSnapshot is called
		snapshot, err := stack.StateSnapshot(createTestBlueprint(), "remote/path")

		// Then it returns nil and no error
		if err != nil || snapshot != nil {
			t.Errorf("Expected nil and no error, got %+v, %v", snapshot, err)
		}
	})

	t.Run("ReturnsAnErrorWhenThePullFails", func(t *testing.T) {
		// Given a state pull that fails
		stack, _ := setup(t, func() (string, error) { return "", fmt.Errorf("connection refused") })

		// When StateSnapshot is called
		_, err := stack.StateSnapshot(createTestBlueprint(), "remote/path")

		// Then the error names the component
		if err == nil || !strings.Contains(err.Error(), "error reading terraform state for remote/path") {
			t.Errorf("Expected a read error, got %v", err)
		}
	})
}

func TestStack_StateSnapshotBackendPointer(t *testing.T) {
	// setup returns a stack on the kubernetes backend whose backend pointer for remote/path holds
	// pointer. A terraform init writes a kubernetes pointer, as terraform does. The returned func
	// reads the pointer.
	setup := func(t *testing.T, pointer string) (*TerraformStack, func() string) {
		t.Helper()
		mocks := setupWindsorStackMocks(t, &SetupOptions{ConfigStr: `
contexts:
  mock-context:
    terraform:
      backend:
        type: kubernetes`})
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		tfDataDir, err := mocks.Runtime.TerraformProvider.GetTFDataDir("remote/path")
		if err != nil {
			t.Fatalf("GetTFDataDir: %v", err)
		}
		pointerPath := filepath.Join(filepath.FromSlash(tfDataDir), "terraform.tfstate")
		files := map[string][]byte{pointerPath: []byte(pointer)}
		mocks.Shims.ReadFile = func(path string) ([]byte, error) {
			if data, ok := files[path]; ok {
				return data, nil
			}
			if path == pointerPath {
				return nil, os.ErrNotExist
			}
			return os.ReadFile(path)
		}
		mocks.Shims.WriteFile = func(path string, data []byte, _ os.FileMode) error {
			files[path] = data
			return nil
		}
		mocks.Shims.Remove = func(path string) error {
			delete(files, path)
			return nil
		}
		mocks.Shell.ExecSilentWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "init" {
				files[pointerPath] = []byte(`{"backend":{"type":"kubernetes"}}`)
			}
			return "", nil
		}
		mocks.Shell.ExecCaptureWithEnvFunc = func(_ string, _ map[string]string, _ ...string) (string, error) {
			return `{"lineage":"abc","serial":3,"resources":[{}]}`, nil
		}
		return stack, func() string { return string(files[pointerPath]) }
	}

	t.Run("KeepsALocalPointer", func(t *testing.T) {
		// Given a component with a local pointer and the kubernetes backend configured
		const localPointer = `{"backend":{"type":"local","config":{"path":"/state/backend.tfstate"}}}`
		stack, read := setup(t, localPointer)

		// When StateSnapshot reads the kubernetes state
		snapshot, err := stack.StateSnapshot(createTestBlueprint(), "remote/path")

		// Then it returns the state and keeps the local pointer for a later -migrate-state
		if err != nil || snapshot == nil || snapshot.Lineage != "abc" {
			t.Fatalf("Expected lineage abc, got %+v, %v", snapshot, err)
		}
		if got := read(); got != localPointer {
			t.Errorf("Expected the local pointer, got %q", got)
		}
	})
}

func TestStack_BackendPointerType(t *testing.T) {
	setup := func(t *testing.T, readFile func(string) ([]byte, error)) *TerraformStack {
		t.Helper()
		mocks := setupWindsorStackMocks(t)
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		mocks.Runtime.TerraformProvider = &terraformRuntime.MockTerraformProvider{
			GetTFDataDirFunc: func(id string) (string, error) { return "/scratch/.terraform/" + id, nil },
		}
		mocks.Shims.ReadFile = readFile
		mocks.Shims.Rename = func(string, string) error { return os.ErrNotExist }
		return stack
	}

	t.Run("ReturnsTheTypeThePointerRecords", func(t *testing.T) {
		// Given a pointer that records the local backend
		var read string
		stack := setup(t, func(path string) ([]byte, error) {
			read = path
			return []byte(`{"backend":{"type":"local","config":{"path":"/x"}}}`), nil
		})

		// When BackendPointerType is called
		backendType, err := stack.BackendPointerType("cni")

		// Then it reads the pointer in TF_DATA_DIR and returns local
		if err != nil || backendType != "local" {
			t.Errorf("Expected local, got %q, %v", backendType, err)
		}
		if read != filepath.FromSlash("/scratch/.terraform/cni/terraform.tfstate") {
			t.Errorf("Expected the pointer path in TF_DATA_DIR, got %q", read)
		}
	})

	t.Run("ReturnsEmptyWhenThereIsNoPointer", func(t *testing.T) {
		// Given no pointer file
		stack := setup(t, func(string) ([]byte, error) { return nil, os.ErrNotExist })

		// When BackendPointerType is called
		backendType, err := stack.BackendPointerType("cni")

		// Then it returns an empty type and no error
		if err != nil || backendType != "" {
			t.Errorf("Expected an empty type, got %q, %v", backendType, err)
		}
	})

	t.Run("ReturnsEmptyForAPointerThatDoesNotParse", func(t *testing.T) {
		// Given a pointer that is not JSON
		stack := setup(t, func(string) ([]byte, error) { return []byte("{"), nil })

		// When BackendPointerType is called
		backendType, err := stack.BackendPointerType("cni")

		// Then it returns an empty type and no error
		if err != nil || backendType != "" {
			t.Errorf("Expected an empty type, got %q, %v", backendType, err)
		}
	})
}

func TestStack_HoldBackendPointer(t *testing.T) {
	// setup returns a stack on real files and funcs that write and read the pointer type of cni.
	setup := func(t *testing.T) (*TerraformStack, func(backendType string), func() string) {
		t.Helper()
		mocks := setupWindsorStackMocks(t)
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		dir := t.TempDir()
		mocks.Runtime.TerraformProvider = &terraformRuntime.MockTerraformProvider{
			GetTFDataDirFunc: func(string) (string, error) { return dir, nil },
		}
		write := func(backendType string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte(`{"backend":{"type":"`+backendType+`"}}`), 0o600); err != nil {
				t.Fatalf("Expected to write the pointer, got %v", err)
			}
		}
		read := func() string {
			t.Helper()
			backendType, err := stack.BackendPointerType("cni")
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			return backendType
		}
		return stack, write, read
	}

	for name, tc := range map[string]struct {
		finish func(fn func(bool) error) error
		want   string
	}{
		"KeepsTheNewPointerAfterAMove":             {func(fn func(bool) error) error { return fn(true) }, "gcs"},
		"RestoresTheOldPointerAfterAFailedMove":    {func(fn func(bool) error) error { return fn(false) }, "s3"},
		"RestoresTheOldPointerAfterAnInterruption": {func(func(bool) error) error { return nil }, "s3"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a held s3 pointer that terraform replaced with a gcs pointer
			stack, write, read := setup(t)
			write("s3")
			finish, err := stack.HoldBackendPointer(&blueprintv1alpha1.Blueprint{}, "cni")
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			write("gcs")

			// When the move ends
			if err := tc.finish(finish); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}

			// Then the pointer names the backend that holds a checked state
			if got := read(); got != tc.want {
				t.Errorf("Expected %s, got %s", tc.want, got)
			}
		})
	}
}

func TestStack_HoldBackendPointer_ConcurrentRead(t *testing.T) {
	// Given a held s3 pointer, and another process that puts it back before terraform writes gcs
	mocks := setupWindsorStackMocks(t)
	stack := NewStack(mocks.Runtime).(*TerraformStack)
	dir := t.TempDir()
	mocks.Runtime.TerraformProvider = &terraformRuntime.MockTerraformProvider{
		GetTFDataDirFunc: func(string) (string, error) { return dir, nil },
	}
	pointer := filepath.Join(dir, "terraform.tfstate")
	if err := os.WriteFile(pointer, []byte(`{"backend":{"type":"s3"}}`), 0o600); err != nil {
		t.Fatalf("Expected to write the pointer, got %v", err)
	}
	finish, err := stack.HoldBackendPointer(&blueprintv1alpha1.Blueprint{}, "cni")
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	if _, err := stack.BackendPointerType("cni"); err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	if err := os.WriteFile(pointer, []byte(`{"backend":{"type":"gcs"}}`), 0o600); err != nil {
		t.Fatalf("Expected to write the pointer, got %v", err)
	}

	// When the move fails
	if err := finish(false); err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	// Then the pointer names s3
	if got, err := stack.BackendPointerType("cni"); err != nil || got != "s3" {
		t.Errorf("Expected s3, got %q, %v", got, err)
	}
}

func TestStack_InterruptedMove(t *testing.T) {
	const s3Pointer = `{"backend":{"type":"s3"}}`
	const gcsPointer = `{"backend":{"type":"gcs"}}`

	// setup returns a stack on real files whose remote/path component has pointer and held files. It
	// also returns the data directory and a func that returns the terraform subcommands that ran.
	setup := func(t *testing.T, pointer, held string) (*TerraformStack, string, func() []string) {
		t.Helper()
		mocks := setupWindsorStackMocks(t, &SetupOptions{ConfigStr: `
contexts:
  mock-context:
    terraform:
      backend:
        type: kubernetes
        kubernetes:
          namespace: new`})
		mocks.Runtime.ContextName = "local"
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		dir, err := mocks.Runtime.TerraformProvider.GetTFDataDir("remote/path")
		if err != nil {
			t.Fatalf("Expected the data directory, got %v", err)
		}
		for path, content := range map[string]string{"terraform.tfstate": pointer, "windsor-held/terraform.tfstate": held} {
			if content == "" {
				continue
			}
			path = filepath.Join(filepath.FromSlash(dir), filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatalf("Expected to create the directory, got %v", err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatalf("Expected to write the pointer, got %v", err)
			}
		}
		var commands []string
		mocks.Shell.ExecSilentWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
			commands = append(commands, strings.Join(args[1:], " "))
			return "", nil
		}
		return stack, filepath.FromSlash(dir), func() []string { return commands }
	}
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}

	t.Run("RepairsAPointerThatAnotherProcessPutBack", func(t *testing.T) {
		// Given a move whose held s3 pointer another process put back after terraform wrote gcs
		stack, dir, commands := setup(t, s3Pointer, "")
		finish, err := stack.HoldBackendPointer(createTestBlueprint(), "remote/path")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte(gcsPointer), 0o600); err != nil {
			t.Fatalf("Expected to write the pointer, got %v", err)
		}
		if _, err := stack.BackendPointerType("remote/path"); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When the move ends with a checked copy
		if err := finish(true); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then one init points the component at the configured backend again
		if got := commands(); len(got) != 1 || !strings.HasPrefix(got[0], "init -reconfigure") {
			t.Errorf("Expected one init -reconfigure, got %v", got)
		}
	})

	t.Run("DestroyStopsAndKeepsTheRecord", func(t *testing.T) {
		for name, destroy := range map[string]func(s *TerraformStack) error{
			"Destroy": func(s *TerraformStack) error {
				_, err := s.Destroy(context.Background(), createTestBlueprint(), "remote/path")
				return err
			},
			"DestroyAll": func(s *TerraformStack) error {
				outcome, err := s.DestroyAll(context.Background(), createTestBlueprint(), true, "local/path")
				if err != nil || len(outcome.Failed) != 1 {
					return fmt.Errorf("unexpected outcome %+v, %w", outcome, err)
				}
				return outcome.Failed[0].Err
			},
		} {
			t.Run(name, func(t *testing.T) {
				// Given an interrupted move from s3 to gcs
				stack, dir, commands := setup(t, gcsPointer, s3Pointer)

				// When the component is destroyed
				err := destroy(stack)

				// Then it fails before any terraform command, and the record of s3 stays
				if err == nil || !strings.Contains(err.Error(), "did not finish, so the s3 backend") {
					t.Errorf("Expected an error about the move, got %v", err)
				}
				if got := commands(); len(got) != 0 {
					t.Errorf("Expected no terraform command, got %v", got)
				}
				if !exists(filepath.Join(dir, "windsor-held", "terraform.tfstate")) || !exists(filepath.Join(dir, "terraform.tfstate")) {
					t.Error("Expected both pointers to stay")
				}
			})
		}
	})

	t.Run("LocalTeardownUsesTheLocalStateOfAnInterruptedMove", func(t *testing.T) {
		// Given an interrupted move from local to kubernetes, and a teardown that set the backend to local
		stack, dir, commands := setup(t, `{"backend":{"type":"kubernetes"}}`, `{"backend":{"type":"local"}}`)
		if err := stack.runtime.ConfigHandler.Set("terraform.backend.type", "local"); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When the component runs init
		err := stack.InitComponent(createTestBlueprint(), "remote/path")

		// Then it runs, and the pointer names local again
		if err != nil || len(commands()) != 1 {
			t.Errorf("Expected one init, got %v, %v", commands(), err)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "terraform.tfstate"))
		if !strings.Contains(string(data), "local") || exists(filepath.Join(dir, "windsor-held", "terraform.tfstate")) {
			t.Errorf("Expected the held local pointer to be back, got %s", data)
		}
	})

	t.Run("KubernetesChangesSeeThePointerFromBeforeTheMove", func(t *testing.T) {
		for name, changed := range map[string]func(s *TerraformStack) (bool, error){
			"Namespace": func(s *TerraformStack) (bool, error) {
				_, changed, err := s.KubernetesNamespaceChange("remote/path")
				return changed, err
			},
			"Location": func(s *TerraformStack) (bool, error) {
				_, changed, err := s.KubernetesLocationChange("remote/path")
				return changed, err
			},
		} {
			t.Run(name, func(t *testing.T) {
				// Given an interrupted move from the kubernetes namespace old to local
				stack, _, _ := setup(t, `{"backend":{"type":"local"}}`, `{"backend":{"type":"kubernetes","config":{"namespace":"old","secret_suffix":"remote-path"}}}`)

				// When the change is read
				got, err := changed(stack)

				// Then the move from old is still to do
				if err != nil || !got {
					t.Errorf("Expected a change, got %v, %v", got, err)
				}
			})
		}
	})
}

func TestStack_LocalStateMoved(t *testing.T) {
	// Given a local state file that a verified move could not remove
	mocks := setupWindsorStackMocks(t)
	stack := NewStack(mocks.Runtime).(*TerraformStack)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state")
	mocks.Runtime.TerraformProvider = &terraformRuntime.MockTerraformProvider{
		GetTFDataDirFunc: func(string) (string, error) { return dir, nil },
		GetStatePathFunc: func(string) (string, error) { return statePath, nil },
	}
	moved := func(t *testing.T) bool {
		t.Helper()
		got, err := stack.LocalStateMoved("cni")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		return got
	}
	if err := stack.MarkLocalStateMoved("cni"); err != nil || moved(t) {
		t.Fatalf("Expected no mark for a missing file, got %v", err)
	}
	if err := os.WriteFile(statePath, []byte(`{"serial":1}`), 0o600); err != nil {
		t.Fatalf("Expected to write the state, got %v", err)
	}
	if moved(t) {
		t.Error("Expected an unmarked file to count as not moved")
	}

	// When the file is marked
	if err := stack.MarkLocalStateMoved("cni"); err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	// Then it counts as moved until its content changes
	if !moved(t) {
		t.Error("Expected the marked file to count as moved")
	}
	if err := os.WriteFile(statePath, []byte(`{"serial":2}`), 0o600); err != nil {
		t.Fatalf("Expected to write the state, got %v", err)
	}
	if moved(t) {
		t.Error("Expected a changed file to count as not moved")
	}
}

func TestParseStateSnapshot_Digest(t *testing.T) {
	digest := func(t *testing.T, data string) string {
		t.Helper()
		snapshot, err := parseStateSnapshot([]byte(data))
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		return snapshot.Digest
	}

	t.Run("IgnoresLineageSerialAndKeyOrder", func(t *testing.T) {
		// Given two states with the same content, a new lineage and serial, and another key order
		a := digest(t, `{"lineage":"a","serial":10,"resources":[{"type":"t","name":"n"}],"outputs":{"x":{"value":1}}}`)
		b := digest(t, `{"outputs":{"x":{"value":1}},"resources":[{"name":"n","type":"t"}],"serial":1,"lineage":"b"}`)

		// Then the digests match
		if a != b {
			t.Errorf("Expected equal digests, got %s and %s", a, b)
		}
	})

	t.Run("ChangesWhenAResourceChanges", func(t *testing.T) {
		// Given two states with one differing resource attribute
		a := digest(t, `{"resources":[{"name":"n","attr":1}]}`)
		b := digest(t, `{"resources":[{"name":"n","attr":2}]}`)

		// Then the digests differ
		if a == b {
			t.Error("Expected different digests")
		}
	})
}
