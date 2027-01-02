package config

import (
	"fmt"
	"strings"

	"github.com/goccy/go-yaml"
)

// Renders context values as YAML annotated from the schema, and redacts sensitive values. Keys the
// schema declares but the values don't set come out commented, so the output doubles as a reference.

// =============================================================================
// Public Functions
// =============================================================================

// SensitiveRedactionMarker stands in for a sensitive value in output, so the field still shows as
// set.
const SensitiveRedactionMarker = "<sensitive>"

// RenderValuesWithDescriptions renders values as YAML in header order, with schema descriptions as
// comments. A nil schema gives YAML without comments. It doesn't redact, so do that first.
func RenderValuesWithDescriptions(values map[string]any, schema map[string]any) string {
	return renderValuesBlock(values, schema, headerOrder(), "")
}

// RedactSensitiveValues overwrites each value at a sensitive path with the marker, in place, and
// returns the same map. A "*" segment matches any key or list item. Missing keys stay missing.
func RedactSensitiveValues(values map[string]any, sensitivePaths []string) map[string]any {
	for _, path := range sensitivePaths {
		redactValueAtPath(values, parsePath(path))
	}
	return values
}

// SensitiveValues returns every scalar found at or under the sensitive paths, as strings. A "*"
// segment matches any key or list item.
func SensitiveValues(values map[string]any, sensitivePaths []string) []string {
	var out []string
	for _, path := range sensitivePaths {
		collectValuesAtPath(values, parsePath(path), &out)
	}
	return out
}

// =============================================================================
// Private Functions
// =============================================================================

// collectValuesAtPath appends the scalars at segments to out. A list can only be crossed with "*".
func collectValuesAtPath(node any, segments []string, out *[]string) {
	if len(segments) == 0 {
		collectScalars(node, out)
		return
	}
	if items, ok := node.([]any); ok && segments[0] == "*" {
		for _, item := range items {
			collectValuesAtPath(item, segments[1:], out)
		}
		return
	}
	current, ok := node.(map[string]any)
	if !ok {
		return
	}
	if segments[0] == "*" {
		for _, child := range current {
			collectValuesAtPath(child, segments[1:], out)
		}
		return
	}
	if child, exists := current[segments[0]]; exists {
		collectValuesAtPath(child, segments[1:], out)
	}
}

// collectScalars appends every non-nil scalar in node to out, walking maps and lists.
func collectScalars(node any, out *[]string) {
	switch v := node.(type) {
	case nil:
	case map[string]any:
		for _, child := range v {
			collectScalars(child, out)
		}
	case []any:
		for _, child := range v {
			collectScalars(child, out)
		}
	case string:
		*out = append(*out, v)
	default:
		*out = append(*out, fmt.Sprint(v))
	}
}

// redactValueAtPath overwrites what segments address, in place. A list can only be crossed with
// "*", and missing keys aren't created.
func redactValueAtPath(node any, segments []string) {
	if len(segments) == 0 {
		return
	}
	if items, ok := node.([]any); ok && segments[0] == "*" {
		for i, item := range items {
			if len(segments) == 1 {
				items[i] = SensitiveRedactionMarker
				continue
			}
			redactValueAtPath(item, segments[1:])
		}
		return
	}
	current, ok := node.(map[string]any)
	if !ok {
		return
	}
	segment := segments[0]
	if len(segments) == 1 {
		if segment == "*" {
			for key := range current {
				current[key] = SensitiveRedactionMarker
			}
			return
		}
		if _, exists := current[segment]; exists {
			current[segment] = SensitiveRedactionMarker
		}
		return
	}
	if segment == "*" {
		for _, child := range current {
			redactValueAtPath(child, segments[1:])
		}
		return
	}
	if child, exists := current[segment]; exists {
		redactValueAtPath(child, segments[1:])
	}
}

// renderValuesBlock renders one level and recurses into objects. Unset keys are commented out, but
// an unset object with declared sub-keys keeps its own key live above them.
func renderValuesBlock(values map[string]any, schema map[string]any, order *keyOrder, indent string) string {
	var sb strings.Builder

	var schemaProps map[string]any
	if schema != nil {
		if props, ok := schema["properties"].(map[string]any); ok {
			schemaProps = props
		}
	}

	keys := order.sort(unionKeys(values, schemaProps))
	for i, key := range keys {
		var val any
		var inValues bool
		if values != nil {
			val, inValues = values[key]
		}

		var desc string
		var propSchema map[string]any
		if schemaProps != nil {
			if raw, ok := schemaProps[key]; ok {
				if ps, ok := raw.(map[string]any); ok {
					propSchema = ps
					if d, ok := ps["description"].(string); ok {
						desc = strings.TrimSpace(d)
					}
				}
			}
		}

		if inValues {
			if desc != "" {
				sb.WriteString(indent + "# " + desc + "\n")
			}
			switch v := val.(type) {
			case map[string]any:
				if len(v) == 0 {
					sb.WriteString(indent + key + ": {}\n")
				} else {
					sb.WriteString(indent + key + ":\n")
					sb.WriteString(renderValuesBlock(v, propSchema, order.child(key), indent+"  "))
				}
			case []any:
				b, err := yaml.Marshal(val)
				if err == nil {
					sb.WriteString(indent + key + ":\n")
					for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
						sb.WriteString(indent + "  " + line + "\n")
					}
				} else {
					sb.WriteString(indent + key + ": []\n")
				}
			default:
				_ = v
				sb.WriteString(marshalKeyValue(key, val, indent))
			}
		} else {
			propType, _ := propSchema["type"].(string)
			if propType == "object" {
				subContent := renderValuesBlock(nil, propSchema, order.child(key), indent+"  ")
				if subContent != "" {
					if desc != "" {
						sb.WriteString(indent + "# " + desc + "\n")
					}
					sb.WriteString(indent + key + ":\n")
					sb.WriteString(subContent)
				} else {
					if desc != "" {
						sb.WriteString(indent + "# " + desc + "\n")
					}
					sb.WriteString(indent + "# " + key + ":\n")
				}
			} else {
				if desc != "" {
					sb.WriteString(indent + "# " + desc + "\n")
				}
				sb.WriteString(indent + "# " + key + ":\n")
			}
		}

		if indent == "" && i < len(keys)-1 {
			sb.WriteString("\n")
		}
	}

	return sb.String()
}

// marshalKeyValue renders one key as YAML, indenting every line. If marshalling fails it falls
// back to %v.
func marshalKeyValue(key string, val any, indent string) string {
	b, err := yaml.Marshal(map[string]any{key: val})
	if err != nil {
		return indent + key + ": " + fmt.Sprintf("%v", val) + "\n"
	}
	result := strings.TrimRight(string(b), "\n")
	if indent == "" {
		return result + "\n"
	}
	lines := strings.Split(result, "\n")
	var sb strings.Builder
	for _, line := range lines {
		sb.WriteString(indent + line + "\n")
	}
	return sb.String()
}

// unionKeys returns the keys of both maps without duplicates, in no particular order.
func unionKeys(values, schemaProps map[string]any) []string {
	seen := make(map[string]bool)
	for k := range values {
		seen[k] = true
	}
	for k := range schemaProps {
		seen[k] = true
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	return keys
}
