package config

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/goccy/go-yaml"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/internal/werror"
)

// The CLI's own schema fragment, merged over every context schema. Another fragment may declare a
// CLI-owned path only with the same type, so the CLI can always interpret what it reads.

// cliSchemaTree caches the decoded CLI fragment for checkCLIOwnedTypes.
var cliSchemaTree = sync.OnceValues(func() (map[string]any, error) {
	var tree map[string]any
	if err := yaml.Unmarshal(cliconfig.Schema(), &tree); err != nil {
		return nil, werror.Wrap(err, "error decoding the CLI schema")
	}
	return tree, nil
})

// =============================================================================
// Private Methods
// =============================================================================

// applyCLISchema merges the CLI fragment over the loaded schema, if there is one.
func (c *configHandler) applyCLISchema() error {
	if c.schemaValidator == nil || c.schemaValidator.Schema == nil {
		return nil
	}
	if err := c.schemaValidator.LoadSchemaFromBytes(cliconfig.Schema()); err != nil {
		return werror.Wrap(err, "error applying the CLI schema")
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// checkCLIOwnedTypes names every path where schemaContent declares a type the CLI doesn't allow.
// Content that won't decode passes here and is left for the schema validator to report.
func checkCLIOwnedTypes(schemaContent []byte) error {
	var incoming map[string]any
	if err := yaml.Unmarshal(schemaContent, &incoming); err != nil || incoming == nil {
		return nil
	}
	tree, err := cliSchemaTree()
	if err != nil {
		return err
	}
	var conflicts []string
	collectTypeConflicts(tree, incoming, "", &conflicts)
	if len(conflicts) == 0 {
		return nil
	}
	sort.Strings(conflicts)
	return werror.New(fmt.Sprintf("The schema redefines settings that the Windsor CLI owns:%s", FormatValidationErrors(conflicts)),
		"Give each listed setting the type that the Windsor CLI defines, or remove it from the schema.", nil)
}

// collectTypeConflicts appends a line per mismatched type, following properties and
// additionalProperties only. It stops below a mismatch.
func collectTypeConflicts(cli, incoming map[string]any, path string, conflicts *[]string) {
	if want, ok := cli["type"].(string); ok {
		if declared, ok := incoming["type"]; ok && !typeAllows(declared, want) {
			*conflicts = append(*conflicts, fmt.Sprintf("%s: type %s, but the CLI requires %s", path, describeType(declared), want))
			return
		}
	}
	cliProperties, _ := cli["properties"].(map[string]any)
	incomingProperties, _ := incoming["properties"].(map[string]any)
	for name, cliChild := range cliProperties {
		cliChildMap, cliOK := cliChild.(map[string]any)
		incomingChild, incomingOK := incomingProperties[name].(map[string]any)
		if cliOK && incomingOK {
			collectTypeConflicts(cliChildMap, incomingChild, joinSchemaPath(path, name), conflicts)
		}
	}
	cliItems, cliOK := cli["additionalProperties"].(map[string]any)
	incomingItems, incomingOK := incoming["additionalProperties"].(map[string]any)
	if cliOK && incomingOK {
		collectTypeConflicts(cliItems, incomingItems, joinSchemaPath(path, "*"), conflicts)
	}
}

// typeAllows reports whether a declared type, a name or a list of names, includes want.
func typeAllows(declared any, want string) bool {
	switch t := declared.(type) {
	case string:
		return t == want
	case []any:
		for _, name := range t {
			if name == want {
				return true
			}
		}
	}
	return false
}

// describeType formats a declared type for an error message.
func describeType(declared any) string {
	if list, ok := declared.([]any); ok {
		names := make([]string, 0, len(list))
		for _, name := range list {
			names = append(names, fmt.Sprint(name))
		}
		return "[" + strings.Join(names, ", ") + "]"
	}
	return fmt.Sprint(declared)
}

// joinSchemaPath appends name to a dotted schema path.
func joinSchemaPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}
