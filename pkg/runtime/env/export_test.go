// Test seams for the black-box tests in env_test. They expose private fields for fault injection and
// state checks, not private methods.

package env

import (
	"io"

	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Test Seams
// =============================================================================

// SetWarningWriter redirects the AWS printer's warnings.
func (e *AwsEnvPrinter) SetWarningWriter(v io.Writer) {
	e.warningWriter = v
}

// ConfigHandler returns the printer's config handler.
func (e *BaseEnvPrinter) ConfigHandler() config.ConfigHandler {
	return e.configHandler
}

// SetShims replaces the printer's shims.
func (e *BaseEnvPrinter) SetShims(v *Shims) {
	e.shims = v
}

// SetWarningWriter redirects the .env printer's warnings.
func (e *DotEnvEnvPrinter) SetWarningWriter(v io.Writer) {
	e.warningWriter = v
}

// Evaluator returns the printer's expression evaluator.
func (e *WindsorEnvPrinter) Evaluator() evaluator.ExpressionEvaluator {
	return e.evaluator
}
