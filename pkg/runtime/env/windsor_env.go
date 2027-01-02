// Windsor's own variables and the context's environment map. This printer must run after the others,
// because it collects their managed names and unsets the ones that nobody manages any more.

package env

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/debug"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/secrets"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Constants
// =============================================================================

// WindsorPrefixedVars are Windsor's own variables. They're listed in WINDSOR_MANAGED_ENV, BUILD_ID
// only when there is one.
var WindsorPrefixedVars = []string{
	"WINDSOR_CONTEXT",
	"WINDSOR_CONTEXT_ID",
	"BUILD_ID",
	"WINDSOR_PROJECT_ROOT",
	"WINDSOR_SESSION_TOKEN",
	"WINDSOR_MANAGED_ENV",
	"WINDSOR_MANAGED_ALIAS",
}

// =============================================================================
// Types
// =============================================================================

// WindsorEnvPrinter prints the WINDSOR_* variables and the context's environment map.
type WindsorEnvPrinter struct {
	BaseEnvPrinter
	evaluator      evaluator.ExpressionEvaluator
	allEnvPrinters []EnvPrinter
}

// =============================================================================
// Constructor
// =============================================================================

// NewWindsorEnvPrinter returns a WindsorEnvPrinter. It panics if shell or configHandler is nil.
// allEnvPrinters are the printers whose managed names it collects.
func NewWindsorEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler, eval evaluator.ExpressionEvaluator, allEnvPrinters []EnvPrinter) *WindsorEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &WindsorEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
		evaluator:      eval,
		allEnvPrinters: allEnvPrinters,
	}
}

// GetEnvVars returns the WINDSOR_* vars, BUILD_ID and the environment map, leaving out cached
// expressions. Keys in the old WINDSOR_MANAGED_ENV that no printer manages now get an empty value
// to unset them. A build ID read error is ignored.
func (e *WindsorEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)

	currentContext := e.configHandler.GetContext()
	envVars["WINDSOR_CONTEXT"] = currentContext

	contextID := e.configHandler.GetString("id", "")
	envVars["WINDSOR_CONTEXT_ID"] = contextID

	projectRoot, err := e.shell.GetProjectRoot()
	if err != nil {
		return nil, werror.Wrap(err, "error retrieving project root")
	}
	envVars["WINDSOR_PROJECT_ROOT"] = projectRoot

	sessionToken, err := e.shell.GetSessionToken()
	if err != nil {
		return nil, werror.Wrap(err, "error retrieving session token")
	}
	envVars["WINDSOR_SESSION_TOKEN"] = sessionToken

	buildID, err := e.getBuildID()
	if err == nil && buildID != "" {
		envVars["BUILD_ID"] = buildID
	}

	originalEnvVars := e.configHandler.GetStringMap("environment")

	for k, v := range originalEnvVars {
		e.SetManagedEnv(k)

		normalizedValue := secrets.NormalizeLegacyBraces(v)

		if evaluator.ContainsExpression(normalizedValue) {
			if existingValue, exists := e.shims.LookupEnv(k); exists {
				if e.shouldUseCache() && !strings.Contains(existingValue, "<ERROR") {
					e.shell.RegisterSecret(existingValue)
					continue
				}
			}
			envVars[k] = e.evaluateEnvValue(normalizedValue)
		} else {
			envVars[k] = normalizedValue
		}
	}

	var allManagedEnv []string
	var allManagedAlias []string

	allManagedEnv = append(allManagedEnv, e.GetManagedEnv()...)
	allManagedAlias = append(allManagedAlias, e.GetManagedAlias()...)

	for _, printer := range e.allEnvPrinters {
		if printer != nil && printer != e {
			allManagedEnv = append(allManagedEnv, printer.GetManagedEnv()...)
			allManagedAlias = append(allManagedAlias, printer.GetManagedAlias()...)
		}
	}

	windsorVars := make([]string, 0, len(WindsorPrefixedVars))
	for _, varName := range WindsorPrefixedVars {
		if varName == "BUILD_ID" {
			if _, exists := envVars["BUILD_ID"]; exists {
				windsorVars = append(windsorVars, varName)
			}
		} else {
			windsorVars = append(windsorVars, varName)
		}
	}
	allManagedEnv = append(allManagedEnv, windsorVars...)

	if prevManagedEnv, exists := e.shims.LookupEnv("WINDSOR_MANAGED_ENV"); exists && prevManagedEnv != "" {
		stillManaged := make(map[string]bool, len(allManagedEnv))
		for _, k := range allManagedEnv {
			stillManaged[k] = true
		}
		for k := range strings.SplitSeq(prevManagedEnv, ",") {
			k = strings.TrimSpace(k)
			if k == "" || stillManaged[k] {
				continue
			}
			if _, alreadySet := envVars[k]; alreadySet {
				continue
			}
			debug.Log("windsor env: unsetting stale managed var %s (no printer reports it this round)", k)
			envVars[k] = ""
		}
	}

	envVars["WINDSOR_MANAGED_ENV"] = strings.Join(allManagedEnv, ",")
	envVars["WINDSOR_MANAGED_ALIAS"] = strings.Join(allManagedAlias, ",")

	return envVars, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// evaluateEnvValue evaluates value with secrets resolved, or returns it as is when there's no
// evaluator.
func (e *WindsorEnvPrinter) evaluateEnvValue(value string) string {
	if e.evaluator == nil {
		return value
	}
	return evaluateExpressionValue(e.evaluator, value)
}

// getBuildID reads .windsor/.build-id without ever creating it. A missing file returns "" and no
// error.
func (e *WindsorEnvPrinter) getBuildID() (string, error) {
	projectRoot, err := e.shell.GetProjectRoot()
	if err != nil {
		return "", werror.Wrap(err, "failed to get project root")
	}

	buildIDPath := filepath.Join(projectRoot, ".windsor", ".build-id")

	if _, err := e.shims.Stat(buildIDPath); os.IsNotExist(err) {
		return "", nil
	}

	data, err := e.shims.ReadFile(buildIDPath)
	if err != nil {
		return "", werror.Wrap(err, "failed to read build ID file")
	}

	return strings.TrimSpace(string(data)), nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*WindsorEnvPrinter)(nil)
