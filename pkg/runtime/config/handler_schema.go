// Schema loading, sensitive path lookup, and context validation for the ConfigHandler. The CLI's
// own schema fragment is merged over every fragment that gets loaded.

package config

import (
	"fmt"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// contextIDRemediation is the hint shown for an invalid context id.
const contextIDRemediation = "Change id in values.yaml or in the --set flag, or remove it so that windsor generates one."

// maxContextIDLength is the DNS label limit.
const maxContextIDLength = 63

// =============================================================================
// Public Methods
// =============================================================================

// GetSchema returns a copy of the loaded schema, or nil. Only the top level is copied, so don't
// modify anything nested.
func (c *configHandler) GetSchema() map[string]any {
	if c.schemaValidator == nil {
		return nil
	}
	src := c.schemaValidator.Schema
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// GetSensitivePaths returns the dotted paths the schema marks `sensitive: true`. Callers scrub
// these from plaintext output. With no schema it returns nil, so nothing counts as sensitive.
func (c *configHandler) GetSensitivePaths() []string {
	if c.schemaValidator == nil {
		return nil
	}
	return c.schemaValidator.GetSensitivePaths()
}

// IsSensitivePath reports whether path is marked sensitive. A "*" in a schema path matches any one
// segment. Only exact depth matches, so a child of a sensitive path doesn't.
func (c *configHandler) IsSensitivePath(path string) bool {
	for _, sensitive := range c.GetSensitivePaths() {
		if sensitivePathMatches(sensitive, path) {
			return true
		}
	}
	return false
}

// LoadSchema reads the file at schemaPath and passes it to LoadSchemaFromBytes.
func (c *configHandler) LoadSchema(schemaPath string) error {
	if c.schemaValidator == nil {
		return fmt.Errorf("runtime not fully initialized: schema validator missing")
	}
	schemaContent, err := c.shims.ReadFile(schemaPath)
	if err != nil {
		return werror.Wrap(err, "failed to read schema file %s", schemaPath)
	}
	return c.LoadSchemaFromBytes(schemaContent)
}

// LoadSchemaFromBytes merges a fragment into the schema, with the CLI's fragment on top, and
// reconverts strings Set earlier. A fragment that retypes a CLI-owned path is rejected before
// anything changes.
func (c *configHandler) LoadSchemaFromBytes(schemaContent []byte) error {
	if c.schemaValidator == nil {
		return fmt.Errorf("runtime not fully initialized: schema validator missing")
	}
	if err := checkCLIOwnedTypes(schemaContent); err != nil {
		return err
	}
	if err := c.schemaValidator.LoadSchemaFromBytes(schemaContent); err != nil {
		return err
	}
	if err := c.applyCLISchema(); err != nil {
		return err
	}
	c.reconvertStringSets()
	return nil
}

// ValidateContextValues checks the context id, then the data against the schema if one is loaded.
// If values.yaml loading already warned about the same errors, the error points back to that
// warning instead of listing them again.
func (c *configHandler) ValidateContextValues() error {
	if err := validateContextID(c.GetString("id")); err != nil {
		return err
	}

	if c.schemaValidator == nil || c.schemaValidator.Schema == nil {
		return nil
	}
	if result, err := c.schemaValidator.Validate(c.data); err != nil {
		return werror.Wrap(err, "error validating context values")
	} else if !result.Valid {
		if c.schemaValidator.ErrorsAlreadyReported(result.Errors) {
			return werror.New("Context values do not match the schema. The values.yaml warning above lists the errors.",
				"Correct the values in values.yaml.", nil)
		}
		return werror.New(fmt.Sprintf("Context values do not match the schema:%s", FormatValidationErrors(result.Errors)),
			"Correct the values listed above in values.yaml or in the --set flags.", nil)
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// validateContextID allows an empty id, or up to 63 lowercase letters, digits and single hyphens,
// starting with a letter and not ending in a hyphen. That keeps it safe inside a domain name.
func validateContextID(id string) error {
	if id == "" {
		return nil
	}
	if len(id) > maxContextIDLength {
		return werror.New(fmt.Sprintf("Context id %q has %d characters. The maximum is %d.", id, len(id), maxContextIDLength), contextIDRemediation, nil)
	}
	if id[0] < 'a' || id[0] > 'z' {
		return werror.New(fmt.Sprintf("Context id %q must start with a lowercase letter (a-z).", id), contextIDRemediation, nil)
	}
	if id[len(id)-1] == '-' {
		return werror.New(fmt.Sprintf("Context id %q must not end with a hyphen.", id), contextIDRemediation, nil)
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '-' {
			return werror.New(fmt.Sprintf("Context id %q must contain only lowercase letters, digits, and hyphens.", id), contextIDRemediation, nil)
		}
		if c == '-' && id[i-1] == '-' {
			return werror.New(fmt.Sprintf("Context id %q must not repeat a hyphen.", id), contextIDRemediation, nil)
		}
	}
	return nil
}
