// The NutanixEnvPrinter exports the Prism Central connection settings of the context.
// The Nutanix Terraform provider reads them from the NUTANIX_* environment variables.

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

// NewNutanixEnvPrinter creates a NutanixEnvPrinter. The evaluator resolves nutanix.password.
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

// GetEnvVars returns the Nutanix environment variables of the current context.
// It sets NUTANIX_ENDPOINT, NUTANIX_PORT, NUTANIX_USERNAME, and NUTANIX_INSECURE from the nutanix block.
// nutanix.password MUST be a ${...} expression. A literal value returns an error, so a plain-text
// password never sits in values.yaml. The resolved password becomes NUTANIX_PASSWORD, and the shell
// registers it as a secret so command output hides it. Each key is registered as managed.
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

// resolvePassword evaluates the nutanix.password expression and registers the result as a secret.
// It returns an error when the value is a literal, when no evaluator is available, or when evaluation fails.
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
