// The state functions of the TerraformStack read and move terraform state.
// It provides the local state checks and the state migration to a new backend.
// It also refreshes the state of a component before an apply or a destroy.

package terraform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	envvars "github.com/windsorcli/cli/pkg/runtime/env"
	terraformruntime "github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Constants
// =============================================================================

// movedStateFile is the file in TF_DATA_DIR with the hash of a local state file that a verified move
// left behind.
const movedStateFile = "windsor-moved-state"

// =============================================================================
// Types
// =============================================================================

// tfStateModule is a node in the module tree emitted by `terraform show -json`. Windsor
// blueprints wrap resources in a `module "main"` block, so the root's own Resources is
// always empty — emptiness must be determined by walking the tree.
type tfStateModule struct {
	Resources    []json.RawMessage `json:"resources"`
	ChildModules []tfStateModule   `json:"child_modules"`
}

// StateSnapshot is the identity, the size, and the content of one terraform state. Lineage and Serial
// come from the state file. Resources counts the resource entries at the top level of the state file.
// Digest is a hash of the resources and the outputs. It does not change when terraform gives a copy of
// the state a new lineage or serial.
type StateSnapshot struct {
	Lineage   string
	Serial    int64
	Resources int
	Digest    string
}

// rawState is the part of a terraform state file that StateSnapshot reads.
type rawState struct {
	Lineage   string            `json:"lineage"`
	Serial    int64             `json:"serial"`
	Resources []json.RawMessage `json:"resources"`
	Outputs   json.RawMessage   `json:"outputs"`
}

// tfState is the minimal shape of `terraform show -json` we need for state emptiness.
type tfState struct {
	Values *struct {
		RootModule tfStateModule `json:"root_module"`
	} `json:"values"`
}

// =============================================================================
// Public Methods
// =============================================================================

// HasLocalStateWithResources reports whether the per-component local state
// file exists and contains at least one resource entry. Reads the file as
// JSON; no terraform invocation. Missing files report (false, nil).
func (s *TerraformStack) HasLocalStateWithResources(componentID string) (bool, error) {
	statePath, err := s.runtime.TerraformProvider.GetStatePath(componentID)
	if err != nil {
		return false, werror.Wrap(err, "error resolving local state path for %s", componentID)
	}
	data, err := s.shims.ReadFile(statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, werror.Wrap(err, "error reading local state file %s", statePath)
	}
	var state struct {
		Resources []json.RawMessage `json:"resources"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return false, werror.Wrap(err, "error parsing local state file %s", statePath)
	}
	return len(state.Resources) > 0, nil
}

// LocalStateSnapshot reads the local state file of the component. It returns nil and no error when
// the file does not exist. It runs no terraform command.
func (s *TerraformStack) LocalStateSnapshot(componentID string) (*StateSnapshot, error) {
	statePath, err := s.runtime.TerraformProvider.GetStatePath(componentID)
	if err != nil {
		return nil, werror.Wrap(err, "error resolving local state path for %s", componentID)
	}
	data, err := s.shims.ReadFile(statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, werror.Wrap(err, "error reading local state file %s", statePath)
	}
	snapshot, err := parseStateSnapshot(data)
	if err != nil {
		return nil, werror.Wrap(err, "error parsing local state file %s", statePath)
	}
	return snapshot, nil
}

// StateSnapshot reads the state of the component from the configured backend with terraform state
// pull. It runs a read-only init first, so it moves no state. It returns nil and no error when the
// backend holds no state for the component. It puts the backend pointer back as it found it, as
// keepBackendPointer describes, so a later -migrate-state still copies from the backend in the pointer.
func (s *TerraformStack) StateSnapshot(blueprint *blueprintv1alpha1.Blueprint, componentID string) (*StateSnapshot, error) {
	component, terraformVars, scopedKeys, terraformArgs, cleanup, err := s.prepareComponentOp(blueprint, componentID)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	defer s.keepBackendPointer(componentID, terraformVars)()

	if err := s.runTerraformInitReadOnly(component, terraformVars, scopedKeys, terraformArgs, defaultInitFlags...); err != nil {
		return nil, err
	}
	return s.pullStateSnapshot(component, terraformVars, scopedKeys)
}

// BackendPointerType returns the backend type that the backend pointer of the component records, or
// "" when there is no pointer. When an earlier move did not finish, it first puts back the pointer
// from before that move, so the component shows as pending again.
func (s *TerraformStack) BackendPointerType(componentID string) (string, error) {
	tfDataDir, err := s.restoredTFDataDir(componentID)
	if err != nil {
		return "", err
	}
	pointer, err := terraformruntime.ReadBackendPointer(&s.shims.Shims, tfDataDir)
	if err != nil {
		return "", werror.Wrap(err, "error reading backend pointer for %s", componentID)
	}
	return pointer.Type, nil
}

// HoldBackendPointer keeps a copy of the backend pointer on disk while a state move runs. Call the
// returned func with true after the copied state matches, or with false to put the old pointer back.
// When the process dies before that call, the next BackendPointerType puts the pointer back. Another
// windsor process can do that too early, so the func repairs the pointer for both results.
func (s *TerraformStack) HoldBackendPointer(blueprint *blueprintv1alpha1.Blueprint, componentID string) (func(moved bool) error, error) {
	tfDataDir, err := s.runtime.TerraformProvider.GetTFDataDir(componentID)
	if err != nil {
		return nil, werror.Wrap(err, "error resolving TF_DATA_DIR for %s", componentID)
	}
	if err := terraformruntime.HoldBackendPointer(&s.shims.Shims, tfDataDir); err != nil {
		return nil, werror.Wrap(err, "error preparing the state move of %s", componentID)
	}
	vars := map[string]string{"TF_DATA_DIR": tfDataDir}
	old, oldErr := s.shims.ReadFile(s.backendPointerPath(vars))
	restore := s.keepBackendPointer(componentID, vars)
	if s.heldPointers == nil {
		s.heldPointers = map[string]bool{}
	}
	s.heldPointers[componentID] = true
	return func(moved bool) error {
		delete(s.heldPointers, componentID)
		s.runtime.TerraformProvider.ForgetUnreadOutputs()
		if !moved {
			restore()
			return terraformruntime.RestoreBackendPointer(&s.shims.Shims, tfDataDir)
		}
		if err := terraformruntime.ReleaseBackendPointer(&s.shims.Shims, tfDataDir); err != nil {
			return err
		}
		current, err := s.shims.ReadFile(s.backendPointerPath(vars))
		if oldErr != nil || err != nil || !bytes.Equal(current, old) {
			return nil
		}
		return s.ReconfigureBackend(blueprint, componentID)
	}, nil
}

// MarkLocalStateMoved records that a verified move copied the local state file of the component. Call
// it when the file can't be removed, because the next apply changes the copy and the two then differ.
func (s *TerraformStack) MarkLocalStateMoved(componentID string) error {
	hash, marker, err := s.localStateHash(componentID)
	if err != nil || hash == "" {
		return err
	}
	if err := s.shims.WriteFile(marker, []byte(hash), 0o600); err != nil {
		return werror.Wrap(err, "error marking the local state of %s as moved", componentID)
	}
	return nil
}

// LocalStateMoved reports whether the local state file of the component is the one that
// MarkLocalStateMoved recorded. It's false after any change of the file.
func (s *TerraformStack) LocalStateMoved(componentID string) (bool, error) {
	hash, marker, err := s.localStateHash(componentID)
	if err != nil || hash == "" {
		return false, err
	}
	recorded, err := s.shims.ReadFile(marker)
	if err != nil && !os.IsNotExist(err) {
		return false, werror.Wrap(err, "error reading the record of the moved state of %s", componentID)
	}
	return string(recorded) == hash, nil
}

// RemoveLocalState removes the per-component local state file (and its
// .backup sibling) under the windsor scratch path. Missing files are
// tolerated.
func (s *TerraformStack) RemoveLocalState(componentID string) error {
	statePath, err := s.runtime.TerraformProvider.GetStatePath(componentID)
	if err != nil {
		return werror.Wrap(err, "error resolving local state path for %s", componentID)
	}
	if err := s.shims.Remove(statePath); err != nil && !os.IsNotExist(err) {
		return werror.Wrap(err, "error removing local state file %s", statePath)
	}
	if err := s.shims.Remove(statePath + ".backup"); err != nil && !os.IsNotExist(err) {
		return werror.Wrap(err, "error removing local state backup %s", statePath)
	}
	return nil
}

// ListLocalStateComponentIDs returns every componentID with local Terraform state on disk,
// whether or not it is still declared in the active blueprint. Thin passthrough:
// TerraformProvider owns the on-disk .tfstate layout.
func (s *TerraformStack) ListLocalStateComponentIDs() ([]string, error) {
	return s.runtime.TerraformProvider.ListLocalStateComponentIDs()
}

// MigrateState runs `terraform init -migrate-state -force-copy` per component to move state
// to the currently configured backend. Components whose directories don't exist on disk are
// skipped and their IDs returned in the skipped slice, paired with any error so callers see
// both what migrated and what didn't. Stops on the first failure; safe to retry.
func (s *TerraformStack) MigrateState(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint) ([]string, error) {
	if blueprint == nil {
		return nil, fmt.Errorf("blueprint not provided")
	}

	currentDir, err := s.shims.Getwd()
	if err != nil {
		return nil, werror.Wrap(err, "error getting current directory")
	}
	defer func() {
		_ = s.shims.Chdir(currentDir)
	}()

	projectRoot := s.runtime.ProjectRoot
	if projectRoot == "" {
		return nil, fmt.Errorf("error getting project root: project root is empty")
	}
	components := s.resolveTerraformComponents(blueprint, projectRoot)

	var backendOverridePaths []string
	defer func() {
		for _, path := range backendOverridePaths {
			_ = s.shims.Remove(path)
		}
	}()

	var skipped []string
	err = presenter.Track(ctx, "terraform:migrate-state", "Migrating terraform state", func(context.Context) error {
		for _, component := range components {
			migrated, err := s.migrateOneComponent(&component, &backendOverridePaths)
			if err != nil {
				return err
			}
			if !migrated {
				skipped = append(skipped, component.GetID())
			}
		}
		return nil
	})
	return skipped, err
}

// MigrateComponentState runs terraform init -migrate-state -force-copy for one component.
// It moves the state of the component to the configured backend. windsor bootstrap calls it
// after it applies the backend component with a local backend. It returns an error if the
// blueprint is nil or a terraform command fails. A component that is not in the blueprint, or a
// component directory that does not exist, returns an error with a remediation hint.
func (s *TerraformStack) MigrateComponentState(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	if blueprint == nil {
		return fmt.Errorf("blueprint not provided")
	}
	if componentID == "" {
		return fmt.Errorf("component ID not provided")
	}

	currentDir, err := s.shims.Getwd()
	if err != nil {
		return werror.Wrap(err, "error getting current directory")
	}
	defer func() {
		_ = s.shims.Chdir(currentDir)
	}()

	projectRoot := s.runtime.ProjectRoot
	if projectRoot == "" {
		return fmt.Errorf("error getting project root: project root is empty")
	}
	components := s.resolveTerraformComponents(blueprint, projectRoot)

	var component *blueprintv1alpha1.TerraformComponent
	for i := range components {
		if components[i].GetID() == componentID {
			component = &components[i]
			break
		}
	}
	if component == nil {
		return werror.New(fmt.Sprintf("terraform component %q not found", componentID), componentNotFoundHint, nil)
	}

	var backendOverridePaths []string
	defer func() {
		for _, path := range backendOverridePaths {
			_ = s.shims.Remove(path)
		}
	}()

	// No progress UI here intentionally: MigrateComponentState runs as a hidden
	// step inside the per-component bootstrap/destroy dance for s3/azurerm. The
	// operator already saw "Applying <component>" before this fires, and adding
	// "Migrating terraform state for <component>" between two applies of the
	// same component reads as redundant noise. Bulk MigrateState (the
	// kubernetes full-cycle path) keeps its progress UI because it's the only
	// visible step covering many components at once.
	migrated, err := s.migrateOneComponent(component, &backendOverridePaths)
	if err != nil {
		return err
	}
	if !migrated {
		return missingComponentDirError(component)
	}
	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// localStateHash returns the hash of the local state file of the component, or "" when there is no
// file. marker is the path of the file that records the hash.
func (s *TerraformStack) localStateHash(componentID string) (hash, marker string, err error) {
	statePath, err := s.runtime.TerraformProvider.GetStatePath(componentID)
	if err != nil {
		return "", "", werror.Wrap(err, "error resolving local state path for %s", componentID)
	}
	tfDataDir, err := s.runtime.TerraformProvider.GetTFDataDir(componentID)
	if err != nil {
		return "", "", werror.Wrap(err, "error resolving TF_DATA_DIR for %s", componentID)
	}
	data, err := s.shims.ReadFile(statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", nil
		}
		return "", "", werror.Wrap(err, "error reading local state file %s", statePath)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), filepath.Join(filepath.FromSlash(tfDataDir), movedStateFile), nil
}

// checkInterruptedMove returns an error when a state move of the component stopped before its end.
// An init in that state can use a backend that holds no state, so a destroy would skip resources that
// still run. It allows the move that this process runs itself. When the state is local and so is the
// configured backend, it puts the pointer back instead, because a teardown works on local state.
func (s *TerraformStack) checkInterruptedMove(componentID string, terraformVars map[string]string) error {
	tfDataDir := terraformVars["TF_DATA_DIR"]
	if tfDataDir == "" || s.heldPointers[componentID] {
		return nil
	}
	heldDir, err := terraformruntime.HeldPointerDir(&s.shims.Shims, tfDataDir)
	if err != nil || heldDir == "" {
		return err
	}
	pointer, err := terraformruntime.ReadBackendPointer(&s.shims.Shims, heldDir)
	if err != nil {
		return err
	}
	if pointer.Type == "local" && s.runtime.ConfigHandler.GetTerraformBackendType() == "local" {
		_, err := s.restoredTFDataDir(componentID)
		return err
	}
	return werror.New(
		fmt.Sprintf("the last state move of %s did not finish, so the %s backend can still hold its state", componentID, pointer.Type),
		fmt.Sprintf("Run windsor apply to finish the move, then run the command again. If the %s backend no longer exists, remove %s first.", pointer.Type, heldDir),
		nil,
	)
}

// restoredTFDataDir returns the TF_DATA_DIR of the component after it puts back the backend pointer
// of a move that did not finish. Call it before you read the pointer to decide on a move.
func (s *TerraformStack) restoredTFDataDir(componentID string) (string, error) {
	tfDataDir, err := s.runtime.TerraformProvider.GetTFDataDir(componentID)
	if err != nil {
		return "", werror.Wrap(err, "error resolving TF_DATA_DIR for %s", componentID)
	}
	if err := terraformruntime.RestoreBackendPointer(&s.shims.Shims, tfDataDir); err != nil {
		return "", werror.Wrap(err, "error resuming the state move of %s", componentID)
	}
	return tfDataDir, nil
}

// pullStateSnapshot runs terraform state pull for an initialized component and parses the output. It
// returns nil when the backend holds no state.
func (s *TerraformStack) pullStateSnapshot(component *blueprintv1alpha1.TerraformComponent, terraformVars map[string]string, scopedKeys []string) (*StateSnapshot, error) {
	terraformCommand := s.runtime.ToolsManager.GetTerraformCommand()
	pullArgs := []string{fmt.Sprintf("-chdir=%s", component.FullPath), "state", "pull"}
	output, err := s.runtime.Shell.ExecCaptureWithEnv(terraformCommand, selectTerraformCommandEnv(terraformVars, false, scopedKeys), pullArgs...)
	if err != nil {
		return nil, werror.Wrap(err, "error reading terraform state for %s", component.Path)
	}
	if strings.TrimSpace(output) == "" {
		return nil, nil
	}
	snapshot, err := parseStateSnapshot([]byte(output))
	if err != nil {
		return nil, werror.Wrap(err, "error parsing terraform state for %s", component.Path)
	}
	return snapshot, nil
}

// migrateOneComponent runs `terraform init -migrate-state -force-copy` for a single
// component, registering any generated backend_override.tf for cleanup via
// backendOverridePaths. Returns (false, nil) when the component's directory does not
// exist (so callers can decide whether absence is an error or a skip), (true, nil) on
// success, and (false, err) on any other failure. Shared by MigrateState (which
// tolerates missing dirs by collecting skipped IDs) and MigrateComponentState (which
// treats a missing dir as an error because the caller is asking for a specific
// component to be migrated). The init installs the providers in the lock file, so a
// migration never changes providers.
func (s *TerraformStack) migrateOneComponent(component *blueprintv1alpha1.TerraformComponent, backendOverridePaths *[]string) (bool, error) {
	if _, statErr := s.shims.Stat(component.FullPath); statErr != nil {
		if os.IsNotExist(statErr) {
			return false, nil
		}
		return false, werror.Wrap(statErr, "error checking component directory %s", component.FullPath)
	}

	terraformVars, scopedKeys, terraformArgs, err := s.setupTerraformEnvironment(*component)
	backendOverridePath := filepath.Join(component.FullPath, "backend_override.tf")
	if _, statErr := s.shims.Stat(backendOverridePath); statErr == nil {
		*backendOverridePaths = append(*backendOverridePaths, backendOverridePath)
	}
	if err != nil {
		return false, err
	}

	if err := s.runTerraformInit(presenter.Background(), component, terraformVars, scopedKeys, terraformArgs, "-migrate-state", "-force-copy"); err != nil {
		return false, err
	}
	return true, nil
}

// hasResources reports whether this module or any descendant contains a resource in state.
func (m tfStateModule) hasResources() bool {
	if len(m.Resources) > 0 {
		return true
	}
	for _, child := range m.ChildModules {
		if child.hasResources() {
			return true
		}
	}
	return false
}

// hasStateResources reports whether the component's state contains any resources at any
// depth in the module tree. Used by destroy to short-circuit already-destroyed components,
// and by plan to classify never-applied components as IsNew (so plan is skipped rather than
// running against empty state, which fails when dependent layers reference upstream state).
func (s *TerraformStack) hasStateResources(component *blueprintv1alpha1.TerraformComponent, terraformVars map[string]string, scopedKeys []string) (bool, error) {
	terraformCommand := s.runtime.ToolsManager.GetTerraformCommand()
	stateShowArgs := []string{fmt.Sprintf("-chdir=%s", component.FullPath), "show", "-json"}
	stateJSON, err := s.runtime.Shell.ExecCaptureWithEnv(terraformCommand, selectTerraformCommandEnv(terraformVars, true, scopedKeys), stateShowArgs...)
	if err != nil {
		return false, werror.Wrap(err, "error reading terraform state JSON for %s", component.Path)
	}
	var state tfState
	if err := json.Unmarshal([]byte(stateJSON), &state); err != nil {
		return false, werror.Wrap(err, "error parsing terraform state JSON for %s", component.Path)
	}
	if state.Values == nil {
		return false, nil
	}
	return state.Values.RootModule.hasResources(), nil
}

// refreshIfStateNonEmpty runs refresh only when the component's state contains resources,
// matching the §4.4 unified refresh policy: if state is empty there is nothing to reconcile,
// so refresh is skipped (and the subsequent plan will surface any deeper config issue with
// a clearer error than refresh would). When state is non-empty and refresh fails, the error
// is reported with presenter.Warn and swallowed — the caller's plan/apply will run anyway, and
// any persistent problem will resurface there with a more actionable message. The state-check
// itself failing is propagated; callers can't safely proceed without knowing whether state is
// empty. Used by Up and Apply; Destroy retains its own refresh handling because its fallback
// (-refresh=true on destroy) is destroy-specific.
func (s *TerraformStack) refreshIfStateNonEmpty(ctx context.Context, component *blueprintv1alpha1.TerraformComponent, terraformVars map[string]string, scopedKeys []string, terraformArgs *envvars.TerraformArgs) error {
	hasResources, err := s.hasStateResources(component, terraformVars, scopedKeys)
	if err != nil {
		return err
	}
	if !hasResources {
		return nil
	}
	if err := s.refreshComponentState(component, terraformVars, scopedKeys, terraformArgs, 0); err != nil {
		presenter.Warn(ctx, fmt.Sprintf("terraform refresh failed for %s; continuing with plan against the last-known state (plan runs with -refresh=false; any persistent state divergence will surface as a plan error): %v", component.Path, err))
	}
	return nil
}

// refreshComponentState runs `terraform refresh` to reconcile state with cloud reality.
// A timeout wraps shell.ErrCommandTimedOut. A zero timeout runs unbounded. See
// refreshBeforeDestroy for how destroy callers bound and classify the result.
func (s *TerraformStack) refreshComponentState(component *blueprintv1alpha1.TerraformComponent, terraformVars map[string]string, scopedKeys []string, terraformArgs *envvars.TerraformArgs, timeout time.Duration) error {
	terraformCommand := s.runtime.ToolsManager.GetTerraformCommand()
	refreshArgs := []string{fmt.Sprintf("-chdir=%s", component.FullPath), "refresh"}
	refreshArgs = append(refreshArgs, terraformArgs.RefreshArgs...)
	refreshEnv := selectTerraformCommandEnv(terraformVars, true, scopedKeys)
	var err error
	if timeout > 0 {
		_, err = s.runtime.Shell.ExecSilentWithEnvAndTimeout(terraformCommand, refreshEnv, refreshArgs, timeout)
	} else {
		_, err = s.runtime.Shell.ExecSilentWithEnv(terraformCommand, refreshEnv, refreshArgs...)
	}
	if err != nil {
		return werror.Wrap(err, "error refreshing terraform state for %s", component.Path)
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// parseStateSnapshot reads the lineage, serial, resource count, and content digest of a terraform
// state file.
func parseStateSnapshot(data []byte) (*StateSnapshot, error) {
	var state rawState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	digest, err := stateDigest(state)
	if err != nil {
		return nil, err
	}
	return &StateSnapshot{Lineage: state.Lineage, Serial: state.Serial, Resources: len(state.Resources), Digest: digest}, nil
}

// stateDigest returns the SHA-256 of the resources and the outputs of a state in canonical JSON, so
// that key order and white space do not change it.
func stateDigest(state rawState) (string, error) {
	content := map[string]any{"resources": state.Resources, "outputs": state.Outputs}
	canonical, err := canonicalJSON(content)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// canonicalJSON returns value as JSON with sorted object keys and exact numbers.
func canonicalJSON(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var generic any
	if err := decoder.Decode(&generic); err != nil {
		return nil, err
	}
	return json.Marshal(generic)
}
