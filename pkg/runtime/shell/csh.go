// The csh rendering prints env vars and aliases in tcsh syntax for the tcsh hook to evaluate. Every
// command ends in a semicolon, because tcsh joins a command substitution into one line.

package shell

import (
	"fmt"
	"maps"
	"sort"
	"strings"
)

// =============================================================================
// Public Methods
// =============================================================================

// RenderCsh returns tcsh setenv and alias commands, env vars first, in key order. An empty value
// gives unsetenv or unalias, and a newline in a value becomes a space. Names that isEnvName or
// isAliasName reject are skipped silently.
func RenderCsh(envVars, aliases map[string]string) string {
	var result strings.Builder
	for _, k := range sortedKeys(envVars) {
		if !isEnvName(k) {
			continue
		}
		if envVars[k] == "" {
			fmt.Fprintf(&result, "unsetenv %s;\n", k)
		} else {
			fmt.Fprintf(&result, "setenv %s %s;\n", k, quoteCsh(envVars[k]))
		}
	}
	for _, k := range sortedKeys(aliases) {
		if !isAliasName(k) {
			continue
		}
		if aliases[k] == "" {
			fmt.Fprintf(&result, "unalias %s;\n", k)
		} else {
			fmt.Fprintf(&result, "alias %s %s;\n", k, quoteCsh(aliases[k]))
		}
	}
	return result.String()
}

// WithRemoved returns a copy of values with an empty entry for each of names that values lacks, so
// RenderCsh unsets them. A name that values already has keeps its value.
func WithRemoved(values map[string]string, names []string) map[string]string {
	result := make(map[string]string, len(values)+len(names))
	maps.Copy(result, values)
	for _, name := range names {
		if _, ok := result[name]; !ok {
			result[name] = ""
		}
	}
	return result
}

// =============================================================================
// Helpers
// =============================================================================

// sortedKeys returns the keys of m in sorted order.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// quoteCsh single-quotes value for tcsh, escaping quotes and "!" and turning newlines into spaces.
// Backslashes go outside the quotes, since the backslash_quote option changes how tcsh reads them
// inside.
func quoteCsh(value string) string {
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.NewReplacer("'", `'\''`, `\`, `'\\'`, "!", `\!`).Replace(value)
	return "'" + value + "'"
}
