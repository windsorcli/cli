// Per-context .env, for operators to supply provider env vars. contexts/<context>/.env may use
// secret() and other expressions, and may hold credentials, so its values are registered for
// output scrubbing.

package env

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/dotenv"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/secrets"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Constants
// =============================================================================

// dotEnvFileName is looked up in the context's config root.
const dotEnvFileName = ".env"

// =============================================================================
// Types
// =============================================================================

// DotEnvEnvPrinter prints the variables of the context's .env file.
type DotEnvEnvPrinter struct {
	BaseEnvPrinter
	evaluator     evaluator.ExpressionEvaluator
	warningWriter io.Writer
}

// =============================================================================
// Constructor
// =============================================================================

// NewDotEnvEnvPrinter returns a DotEnvEnvPrinter. It panics if shell or configHandler is nil. With a
// nil eval, expressions pass through unevaluated.
func NewDotEnvEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler, eval evaluator.ExpressionEvaluator) *DotEnvEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &DotEnvEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
		evaluator:      eval,
		warningWriter:  os.Stderr,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetEnvVars loads the .env file, and returns an empty map if there isn't one. An expression whose
// key is already in the environment is left out rather than re-evaluated, unless NO_CACHE turns
// caching off or the old value is an error. Loose file permissions only warn.
func (e *DotEnvEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)

	configRoot, err := e.configHandler.GetConfigRoot()
	if err != nil {
		return nil, werror.Wrap(err, "error retrieving config root")
	}

	dotEnvPath := filepath.Join(configRoot, dotEnvFileName)

	info, err := e.shims.Stat(dotEnvPath)
	if err != nil {
		if os.IsNotExist(err) {
			return envVars, nil
		}
		return nil, werror.Wrap(err, "error checking %s", dotEnvPath)
	}

	e.warnOnLoosePermissions(dotEnvPath, info.Mode())

	data, err := e.shims.ReadFile(dotEnvPath)
	if err != nil {
		return nil, werror.Wrap(err, "error reading %s", dotEnvPath)
	}

	for k, v := range dotenv.Parse(string(data)) {
		e.SetManagedEnv(k)

		normalizedValue := secrets.NormalizeLegacyBraces(v)

		if e.evaluator != nil && evaluator.ContainsExpression(normalizedValue) {
			if existingValue, exists := e.shims.LookupEnv(k); exists &&
				e.shouldUseCache() && !strings.Contains(existingValue, "<ERROR") {
				e.shell.RegisterSecret(existingValue)
				continue
			}
			envVars[k] = evaluateExpressionValue(e.evaluator, normalizedValue)
		} else {
			envVars[k] = normalizedValue
		}
		e.shell.RegisterSecret(envVars[k])
	}

	return envVars, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// warnOnLoosePermissions warns if group or others can access path. It does nothing on Windows,
// where the mode bits don't reflect the ACLs.
func (e *DotEnvEnvPrinter) warnOnLoosePermissions(path string, mode os.FileMode) {
	dotenv.WarnOnLoosePermissions(e.warningWriter, e.shims.Goos(), path, mode)
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*DotEnvEnvPrinter)(nil)
