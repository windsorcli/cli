// The base env printer. Each tool or platform has a printer that returns env vars and aliases, and
// BaseEnvPrinter tracks which names Windsor set so they can be unset later without touching values
// the operator set.

package env

import (
	"slices"
	"strings"

	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/dotenv"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// EnvPrinter produces the env vars and aliases of one tool or platform. Output is only scrubbed of
// secrets registered with the shell, so a printer that emits one without going through secret()
// has to call shell.RegisterSecret itself.
type EnvPrinter interface {
	GetEnvVars() (map[string]string, error)
	GetAlias() (map[string]string, error)
	PostEnvHook(directory ...string) error
	GetManagedEnv() []string
	GetManagedAlias() []string
	SetManagedEnv(env string)
	Reset()
}

// BaseEnvPrinter holds the dependencies and managed-name lists that the printers embed.
type BaseEnvPrinter struct {
	EnvPrinter
	shell         shell.Shell
	configHandler config.ConfigHandler
	shims         *Shims
	managedEnv    []string
	managedAlias  []string
}

// =============================================================================
// Constructor
// =============================================================================

// NewBaseEnvPrinter returns a BaseEnvPrinter with real shims. It panics if shell or configHandler
// is nil.
func NewBaseEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler) *BaseEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &BaseEnvPrinter{
		shell:         shell,
		configHandler: configHandler,
		shims:         NewShims(),
	}
}

// GetEnvVars returns an empty map. Printers override it.
func (e *BaseEnvPrinter) GetEnvVars() (map[string]string, error) {
	return map[string]string{}, nil
}

// GetAlias returns an empty map, for printers that have no aliases.
func (e *BaseEnvPrinter) GetAlias() (map[string]string, error) {
	return map[string]string{}, nil
}

// PostEnvHook does nothing. Printers with work to do after the env is set override it.
func (e *BaseEnvPrinter) PostEnvHook(directory ...string) error {
	return nil
}

// GetManagedEnv returns the env var names passed to SetManagedEnv. It's the internal slice, not a
// copy.
func (e *BaseEnvPrinter) GetManagedEnv() []string {
	return e.managedEnv
}

// GetManagedAlias returns the managed alias names. It's the internal slice, not a copy.
func (e *BaseEnvPrinter) GetManagedAlias() []string {
	return e.managedAlias
}

// SetManagedEnv records env as a name Windsor manages. Duplicates are ignored.
func (e *BaseEnvPrinter) SetManagedEnv(env string) {
	if slices.Contains(e.managedEnv, env) {
		return
	}
	e.managedEnv = append(e.managedEnv, env)
}

// ShouldSetManagedValue reports whether a printer may set key: it's unset, or WINDSOR_MANAGED_ENV
// shows Windsor set it. Otherwise it's the operator's, even if empty, and should be left alone.
func (e *BaseEnvPrinter) ShouldSetManagedValue(key string) bool {
	_, exists := e.shims.LookupEnv(key)
	if !exists {
		return true
	}

	managedEnvStr := e.shims.Getenv("WINDSOR_MANAGED_ENV")
	for _, managedKey := range strings.Split(managedEnvStr, ",") {
		if strings.TrimSpace(managedKey) == key {
			return true
		}
	}
	return false
}

// Reset clears the managed lists, then calls shell.Reset, which unsets everything named in
// WINDSOR_MANAGED_ENV and WINDSOR_MANAGED_ALIAS and prints the unset commands.
func (e *BaseEnvPrinter) Reset() {
	e.managedEnv = make([]string, 0)
	e.managedAlias = make([]string, 0)
	e.shell.Reset()
}

// =============================================================================
// Private Methods
// =============================================================================

// shouldUseCache reports whether values already in the environment can be reused. It's true unless
// NO_CACHE is set to something other than "", "0", "false" or "False".
func (e *BaseEnvPrinter) shouldUseCache() bool {
	return dotenv.ShouldUseCache(e.shims.LookupEnv)
}

// =============================================================================
// Helpers
// =============================================================================

// evaluateExpressionValue evaluates value with secrets resolved. A failure comes back in the value
// as "<ERROR: ...>" rather than as an error, and a nil result is the empty string.
func evaluateExpressionValue(eval evaluator.ExpressionEvaluator, value string) string {
	return dotenv.EvaluateExpressionValue(eval, value)
}
