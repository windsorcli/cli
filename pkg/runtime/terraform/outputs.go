// The output functions read the Terraform outputs of a component and cache them.
// They run terraform output in a scoped context and restore the environment after the run.
// The terraform_output helper of the evaluator calls them to resolve output expressions.
// ClearCache removes the cached outputs so that the next read runs Terraform again.

package terraform

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Constants
// =============================================================================

// terraformOutputUsage tells the operator how to call the terraform_output helper.
const terraformOutputUsage = `Call terraform_output with a component ID and an output key, such as terraform_output("network", "vpc_id").`

// =============================================================================
// Types
// =============================================================================

// terraformContext provides a scoped environment for Terraform operations with automatic cleanup.
type terraformContext struct {
	ComponentID         string
	Component           *blueprintv1alpha1.TerraformComponent
	AbsModulePath       string
	TerraformArgs       *TerraformArgs
	BackendOverridePath string
	originalEnvVars     map[string]string
	provider            *DefaultTerraformProvider
}

// localState is the part of a local terraform state file that the output functions read.
type localState struct {
	Resources []json.RawMessage `json:"resources"`
	Outputs   json.RawMessage   `json:"outputs"`
}

// =============================================================================
// Public Methods
// =============================================================================

// GetTerraformOutputs returns the output values of a component from 'terraform output -json'.
// It prepares TF_DATA_DIR and the backend override, and it runs init and retries once when output fails.
// Before that init, it copies the module lock file of a blueprint component into the wrapper.
// It returns an empty map and no error when the component has no outputs, so the ?? operator can fall back.
// It returns an error when the JSON does not parse, or when a blueprint module has no lock file.
// It runs the command on the capture path, so --verbose never prints sensitive outputs.
// A component whose state is not in the configured backend takes the path of movingOutputs instead.
func (p *DefaultTerraformProvider) GetTerraformOutputs(componentID string) (map[string]any, error) {
	pointer, source, heldDir, err := p.stateBackend(componentID)
	if err != nil {
		return nil, err
	}
	if source != "" {
		return p.movingOutputs(componentID, source, heldDir)
	}
	return p.withTerraformContext(componentID, func(ctx *terraformContext) (map[string]any, error) {
		terraformCommand := ctx.provider.toolsManager.GetTerraformCommand()
		if terraformCommand == "" {
			terraformCommand = "terraform"
		}

		outputArgs := []string{fmt.Sprintf("-chdir=%s", ctx.AbsModulePath), "output", "-json"}
		output, err := ctx.provider.shell.ExecCaptureWithEnv(terraformCommand, nil, outputArgs...)
		if err != nil {
			if p.locationChanged(pointer, ctx) {
				p.warnUnreadOutputs(componentID, pointer.Type, err)
				return make(map[string]any), nil
			}
			if UsesModuleLock(ctx.Component, terraformCommand) {
				if _, syncErr := SyncModuleLock(&ctx.provider.Shims.Shims, ctx.Component, ctx.AbsModulePath, ctx.TerraformArgs.TFDataDir); syncErr != nil {
					if errors.Is(syncErr, ErrMissingBlueprintLock) {
						return make(map[string]any), syncErr
					}
					return make(map[string]any), nil
				}
			}
			chdirInitArgs := []string{fmt.Sprintf("-chdir=%s", ctx.AbsModulePath), "init", "-reconfigure"}
			chdirInitArgs = append(chdirInitArgs, ctx.TerraformArgs.InitArgs...)
			_, initErr := ctx.provider.shell.ExecSilent(terraformCommand, chdirInitArgs...)
			if initErr != nil {
				return make(map[string]any), nil
			}
			output, err = ctx.provider.shell.ExecCaptureWithEnv(terraformCommand, nil, outputArgs...)
			if err != nil {
				return make(map[string]any), nil
			}
		}

		return p.parseOutputs(componentID, output)
	})
}

// CacheOutputs proactively fetches and caches all outputs for a component.
// This is called after terraform apply to warm the cache, so subsequent terraform_output()
// calls for this component will hit the cache instead of running terraform output again. It also
// forgets the failed reads, because the apply can make the backend of another component reachable.
func (p *DefaultTerraformProvider) CacheOutputs(componentID string) error {
	p.ForgetUnreadOutputs()
	outputs, err := p.GetTerraformOutputs(componentID)
	if err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.cache[componentID] == nil {
		p.cache[componentID] = make(map[string]any)
	}
	maps.Copy(p.cache[componentID], outputs)

	return nil
}

// ClearCache clears the session cache for all components and the config scope.
// This invalidates cached Terraform components, output values, and scope used for input evaluation,
// forcing them to be reloaded from the blueprint and re-set by the next composition.
// This is useful when the blueprint has been modified or when outputs need to be refreshed.
func (p *DefaultTerraformProvider) ClearCache() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cache = make(map[string]map[string]any)
	p.unread = make(map[string]bool)
	p.components = nil
	p.configScope = nil
}

// ForgetUnreadOutputs lets the next expression try each backend again that did not answer before.
// Call it after a change that can make a backend readable, such as new credentials or a state move.
func (p *DefaultTerraformProvider) ForgetUnreadOutputs() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unread = make(map[string]bool)
}

// =============================================================================
// Private Methods
// =============================================================================

// stateBackend returns the backend pointer of a component, and the backend type that holds its state
// when that isn't the configured one. The source is "" when no move is pending. When a move holds the
// pointer, heldDir is the directory with the held one. It changes no file, because the move can still
// run in another process.
func (p *DefaultTerraformProvider) stateBackend(componentID string) (pointer BackendPointer, source, heldDir string, err error) {
	tfDataDir, err := p.GetTFDataDir(componentID)
	if err != nil {
		return BackendPointer{}, "", "", werror.Wrap(err, "error resolving TF_DATA_DIR for %s", componentID)
	}
	heldDir, err = HeldPointerDir(&p.Shims.Shims, tfDataDir)
	if err != nil {
		return BackendPointer{}, "", "", err
	}
	if heldDir != "" {
		tfDataDir = heldDir
	}
	pointer, err = ReadBackendPointer(&p.Shims.Shims, tfDataDir)
	if err != nil {
		return BackendPointer{}, "", "", err
	}
	if heldDir != "" && pointer.Type != "" && pointer.Type != "local" {
		return pointer, pointer.Type, heldDir, nil
	}
	source, err = PendingMoveSource(pointer.Type, p.configHandler.GetTerraformBackendType(), func() (bool, error) {
		state, err := p.readLocalState(componentID)
		return len(state.Resources) > 0, err
	})
	return pointer, source, "", err
}

// movingOutputs returns the outputs of a component whose state still has to move from the source
// backend. It never runs init, which would lose the record of where the state is. A failed read gives
// a warning and no outputs, because a destroy has to go on after the cluster with the state is gone.
// With a heldDir, terraform uses the pointer in that directory.
func (p *DefaultTerraformProvider) movingOutputs(componentID, source, heldDir string) (map[string]any, error) {
	if source == "local" {
		state, err := p.readLocalState(componentID)
		if err != nil {
			return nil, err
		}
		return p.parseOutputs(componentID, string(state.Outputs))
	}
	return p.withTerraformContext(componentID, func(ctx *terraformContext) (map[string]any, error) {
		if err := p.writeBackendOverride(ctx.AbsModulePath, source); err != nil {
			return nil, err
		}
		command := p.toolsManager.GetTerraformCommand()
		if command == "" {
			command = "terraform"
		}
		var env map[string]string
		if heldDir != "" {
			env = map[string]string{"TF_DATA_DIR": filepath.ToSlash(heldDir)}
		}
		output, err := p.shell.ExecCaptureWithEnv(command, env, fmt.Sprintf("-chdir=%s", ctx.AbsModulePath), "output", "-json")
		if err != nil {
			p.warnUnreadOutputs(componentID, source, err)
			return make(map[string]any), nil
		}
		return p.parseOutputs(componentID, output)
	})
}

// warnUnreadOutputs warns that Windsor can't read the outputs of a component from the backend that
// still holds its state. Expressions then get no outputs until ForgetUnreadOutputs runs, because each
// new read of a backend that is gone waits for a timeout.
func (p *DefaultTerraformProvider) warnUnreadOutputs(componentID, source string, err error) {
	fmt.Fprintf(p.warningWriter, "Warning: could not read the terraform outputs of %s from the %s backend, which still holds its state: %v\n", componentID, source, err)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unread[componentID] = true
}

// locationChanged reports whether the configured backend keeps the state of a component in another
// place than its pointer records, such as another bucket. The backend type is the same for both.
func (p *DefaultTerraformProvider) locationChanged(pointer BackendPointer, ctx *terraformContext) bool {
	if pointer.Type != p.configHandler.GetTerraformBackendType() {
		return false
	}
	location, _ := pointer.Drift(ctx.TerraformArgs.InitArgs, ctx.AbsModulePath)
	return location
}

// readLocalState reads the local state file of a component. It returns an empty state when the file
// doesn't exist.
func (p *DefaultTerraformProvider) readLocalState(componentID string) (localState, error) {
	var state localState
	statePath, err := p.GetStatePath(componentID)
	if err != nil {
		return state, werror.Wrap(err, "error resolving local state path for %s", componentID)
	}
	data, err := p.Shims.ReadFile(statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return state, nil
		}
		return state, werror.Wrap(err, "error reading local state file %s", statePath)
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, werror.Wrap(err, "error parsing local state file %s", statePath)
	}
	return state, nil
}

// parseOutputs returns the values in the JSON that terraform output prints. A state file holds its
// outputs in the same format.
func (p *DefaultTerraformProvider) parseOutputs(componentID, output string) (map[string]any, error) {
	result := make(map[string]any)
	if strings.TrimSpace(output) == "" || strings.TrimSpace(output) == "{}" {
		return result, nil
	}
	var outputs map[string]any
	if err := p.Shims.JsonUnmarshal([]byte(output), &outputs); err != nil {
		return result, werror.Wrap(err, "failed to parse terraform output JSON for component '%s'", componentID)
	}
	for key, value := range outputs {
		if valueMap, ok := value.(map[string]any); ok {
			if outputValue, exists := valueMap["value"]; exists {
				result[key] = outputValue
			}
		}
	}
	return result, nil
}

// registerTerraformOutputHelper adds the terraform_output(component, key) helper to the evaluator.
// Blueprint expressions use the helper to read the outputs of other components through getOutput.
// Arguments other than two strings return an error with the usage as the hint.
func (p *DefaultTerraformProvider) registerTerraformOutputHelper(evaluator evaluator.ExpressionEvaluator) {
	evaluator.Register("terraform_output", func(params []any, deferred bool) (any, error) {
		if len(params) != 2 {
			return nil, werror.New(fmt.Sprintf("terraform_output() requires exactly 2 arguments (component, key), got %d", len(params)), terraformOutputUsage, nil)
		}
		component, ok := params[0].(string)
		if !ok {
			return nil, werror.New(fmt.Sprintf("terraform_output() component must be a string, got %T", params[0]), terraformOutputUsage, nil)
		}
		key, ok := params[1].(string)
		if !ok {
			return nil, werror.New(fmt.Sprintf("terraform_output() key must be a string, got %T", params[1]), terraformOutputUsage, nil)
		}
		expr := fmt.Sprintf(`terraform_output("%s", "%s")`, component, key)
		value, err := p.getOutput(component, key, expr, deferred)
		if err != nil {
			return nil, err
		}
		return value, nil
	}, new(func(string, string) any))
}

// getOutput returns one output value of a Terraform component.
// The first request for a component fetches all of its outputs and caches them.
// A cached component without the key returns nil, because the cache holds the complete set.
// When deferred is false, it returns a DeferredError so that the caller keeps the expression.
// When deferred is true, it returns the value, or nil when the key is absent.
// A nil value for both unapplied and partly destroyed components lets the ?? operator fall back.
func (p *DefaultTerraformProvider) getOutput(componentID, key string, expression string, deferred bool) (any, error) {
	if !deferred {
		return nil, &evaluator.DeferredError{
			Expression: expression,
			Message:    fmt.Sprintf("terraform output '%s' for component %s is deferred", key, componentID),
		}
	}

	p.mu.RLock()
	if cached, exists := p.cache[componentID]; exists {
		if value, exists := cached[key]; exists {
			p.mu.RUnlock()
			return value, nil
		}
		p.mu.RUnlock()
		return nil, nil
	}
	unread := p.unread[componentID]
	p.mu.RUnlock()
	if unread {
		return nil, nil
	}

	outputs, err := p.GetTerraformOutputs(componentID)
	if err != nil {
		return nil, werror.Wrap(err, "failed to get terraform outputs for component '%s'", componentID)
	}
	if len(outputs) == 0 {
		return nil, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if cached, exists := p.cache[componentID]; exists {
		if value, exists := cached[key]; exists {
			return value, nil
		}
	}

	if p.cache[componentID] == nil {
		p.cache[componentID] = make(map[string]any)
	}

	maps.Copy(p.cache[componentID], outputs)

	if value, exists := outputs[key]; exists {
		return value, nil
	}

	return nil, nil
}

// prepareTerraformContext sets up the Terraform environment of a component for one run.
// It resolves the module path, generates the arguments, sets the env vars, and writes the backend override file.
// It returns the context and the original env vars, so the caller can restore them after the run.
// An unknown component ID returns an error with a hint.
func (p *DefaultTerraformProvider) prepareTerraformContext(componentID string) (*terraformContext, map[string]string, error) {
	component := p.GetTerraformComponent(componentID)
	if component == nil {
		return nil, nil, werror.New(fmt.Sprintf("component not found: %s", componentID),
			"Check that the blueprint has a terraform component with this ID.", nil)
	}

	absModulePath, err := p.resolveModulePath(component)
	if err != nil {
		return nil, nil, werror.Wrap(err, "failed to resolve module path")
	}

	terraformArgs, err := p.GenerateTerraformArgs(componentID, false)
	if err != nil {
		return nil, nil, werror.Wrap(err, "failed to generate terraform args")
	}

	envVars, err := p.getBaseEnvVarsForComponent(terraformArgs)
	if err != nil {
		return nil, nil, werror.Wrap(err, "failed to get base env vars")
	}

	originalEnvVars, err := p.applyEnvVars(envVars)
	if err != nil {
		return nil, nil, werror.Wrap(err, "failed to apply env vars")
	}

	if err := p.GenerateBackendOverride(absModulePath); err != nil {
		p.restoreEnvVars(originalEnvVars)
		return nil, nil, werror.Wrap(err, "failed to generate backend override")
	}

	backendOverridePath := filepath.Join(absModulePath, "backend_override.tf")

	ctx := &terraformContext{
		ComponentID:         componentID,
		Component:           component,
		AbsModulePath:       absModulePath,
		TerraformArgs:       terraformArgs,
		BackendOverridePath: backendOverridePath,
		originalEnvVars:     originalEnvVars,
		provider:            p,
	}

	return ctx, originalEnvVars, nil
}

// withTerraformContext sets up a Terraform environment context for a component, executes the provided function,
// and ensures cleanup. This helper ensures that environment variables are properly set, backend overrides
// are created, and all resources are cleaned up after the function completes, even if it returns an error.
// This pattern provides a safe way to execute Terraform operations in an isolated environment context.
// Returns the result of the function. Returns empty map without error if context cannot be prepared
// (component not found, etc.), enabling graceful fallback via ?? operator in expressions.
func (p *DefaultTerraformProvider) withTerraformContext(componentID string, fn func(*terraformContext) (map[string]any, error)) (map[string]any, error) {
	ctx, originalEnvVars, err := p.prepareTerraformContext(componentID)
	if err != nil {
		return nil, werror.Wrap(err, "failed to prepare terraform context for component '%s'", componentID)
	}

	cleanup := func() {
		if _, err := p.Shims.Stat(ctx.BackendOverridePath); err == nil {
			_ = p.Shims.Remove(ctx.BackendOverridePath)
		}
		p.restoreEnvVars(originalEnvVars)
	}
	defer cleanup()

	return fn(ctx)
}

// applyEnvVars applies environment variables and returns a map of original values for restoration.
// It stores the current value of each environment variable before setting the new value, allowing
// the caller to restore the original environment state. If setting any variable fails, it attempts
// to restore all previously set variables before returning the error.
func (p *DefaultTerraformProvider) applyEnvVars(envVars map[string]string) (map[string]string, error) {
	originalEnvVars := make(map[string]string)
	for key, value := range envVars {
		originalValue := p.Shims.Getenv(key)
		originalEnvVars[key] = originalValue
		if err := p.Shims.Setenv(key, value); err != nil {
			p.restoreEnvVars(originalEnvVars)
			return nil, err
		}
	}
	return originalEnvVars, nil
}

// restoreEnvVar restores an environment variable to its original value or unsets it if it was empty.
// This is used to clean up environment variables that were temporarily set for Terraform operations,
// ensuring that the process environment is restored to its original state after operations complete.
func (p *DefaultTerraformProvider) restoreEnvVar(key, originalValue string) {
	if originalValue != "" {
		_ = p.Shims.Setenv(key, originalValue)
	} else {
		_ = p.Shims.Unsetenv(key)
	}
}

// restoreEnvVars restores environment variables to their original values or unsets them if they were empty.
// This iterates through the provided map of original values and restores each environment variable,
// ensuring that all temporarily set environment variables are cleaned up after Terraform operations complete.
func (p *DefaultTerraformProvider) restoreEnvVars(originalEnvVars map[string]string) {
	for key, originalValue := range originalEnvVars {
		p.restoreEnvVar(key, originalValue)
	}
}
