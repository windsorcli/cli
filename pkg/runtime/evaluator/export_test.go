// Test seams that give package evaluator_test access to private fields, not private methods.

package evaluator

import (
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Seams
// =============================================================================

// ConfigHandler returns the config handler.
func (e *DefaultExpressionEvaluator) ConfigHandler() config.ConfigHandler {
	return e.configHandler
}

// ProjectRoot returns the project root.
func (e *DefaultExpressionEvaluator) ProjectRoot() string {
	return e.projectRoot
}

// TemplateData returns the in-memory template files.
func (e *DefaultExpressionEvaluator) TemplateData() map[string][]byte {
	return e.templateData
}

// TemplateRoot returns the template root.
func (e *DefaultExpressionEvaluator) TemplateRoot() string {
	return e.templateRoot
}
