// Nutanix environment for the context. The Nutanix Terraform provider reads the Prism Central
// connection settings from the NUTANIX_* variables.

package env

import (
	"fmt"
	"strconv"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// NutanixEnvPrinter prints the Nutanix environment variables of the context.
type NutanixEnvPrinter struct {
	BaseEnvPrinter
	evaluator evaluator.ExpressionEvaluator
}

// =============================================================================
// Constructor
// =============================================================================

// NewNutanixEnvPrinter returns a NutanixEnvPrinter. It panics if shell or configHandler is nil. eval
// resolves nutanix.password.
func NewNutanixEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler, eval evaluator.ExpressionEvaluator) *NutanixEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &NutanixEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
		evaluator:      eval,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetEnvVars returns the NUTANIX_* vars from the nutanix block and marks them managed. A
// nutanix.password with no ${...} expression, or one that fails to resolve, fails the whole call.
func (e *NutanixEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)

	cfg := e.configHandler.GetHeader()
	if cfg == nil || cfg.Nutanix == nil {
		return envVars, nil
	}
	n := cfg.Nutanix

	if n.Endpoint != nil {
		envVars["NUTANIX_ENDPOINT"] = *n.Endpoint
	}
	if n.Port != nil {
		envVars["NUTANIX_PORT"] = strconv.Itoa(*n.Port)
	}
	if n.Username != nil {
		envVars["NUTANIX_USERNAME"] = *n.Username
	}
	if n.Insecure != nil {
		envVars["NUTANIX_INSECURE"] = strconv.FormatBool(*n.Insecure)
	}
	if n.Password != nil {
		password, err := e.resolvePassword(*n.Password)
		if err != nil {
			return nil, err
		}
		envVars["NUTANIX_PASSWORD"] = password
	}

	for key := range envVars {
		e.SetManagedEnv(key)
	}

	return envVars, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// resolvePassword evaluates value and registers the result with the shell as a secret. It errors if
// value has no expression, there's no evaluator, or evaluation fails. A nil result is "".
func (e *NutanixEnvPrinter) resolvePassword(value string) (string, error) {
	if !evaluator.ContainsExpression(value) {
		return "", fmt.Errorf("nutanix.password must be a ${...} expression such as ${secret(\"sops.nutanix_password\")} or ${env(\"NUTANIX_PASSWORD\")}, not a literal value")
	}
	if e.evaluator == nil {
		return "", fmt.Errorf("cannot resolve nutanix.password: no expression evaluator")
	}
	result, err := e.evaluator.Evaluate(value, "", nil, true)
	if err != nil {
		return "", werror.Wrap(err, "error resolving nutanix.password")
	}
	if result == nil {
		return "", nil
	}
	password := fmt.Sprint(result)
	e.shell.RegisterSecret(password)
	return password, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*NutanixEnvPrinter)(nil)
