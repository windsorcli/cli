package config

import (
	"slices"
	"strings"
)

// Map and path utilities shared by the accessors, the resolver and persistence.

// =============================================================================
// Helpers
// =============================================================================

// getValueByPathFromMap returns the value at pathKeys, or nil if any step is missing or isn't a
// map[string]any. An empty path gives nil too.
func getValueByPathFromMap(data map[string]any, pathKeys []string) any {
	if len(pathKeys) == 0 {
		return nil
	}

	current := any(data)
	for _, key := range pathKeys {
		if m, ok := current.(map[string]any); ok {
			val, exists := m[key]
			if !exists {
				return nil
			}
			current = val
		} else {
			return nil
		}
	}

	return current
}

// hasValueAtPath reports whether every key in pathKeys exists, even if the last value is nil.
func hasValueAtPath(data map[string]any, pathKeys []string) bool {
	if len(pathKeys) == 0 {
		return false
	}
	current := any(data)
	for _, key := range pathKeys {
		next, ok := current.(map[string]any)
		if !ok {
			return false
		}
		val, exists := next[key]
		if !exists {
			return false
		}
		current = val
	}
	return true
}

// setValueInMap sets value at pathKeys, creating maps on the way. A non-map in the way is replaced
// without warning.
func setValueInMap(data map[string]any, pathKeys []string, value any) {
	if len(pathKeys) == 0 {
		return
	}

	if len(pathKeys) == 1 {
		data[pathKeys[0]] = value
		return
	}

	current := data
	for i := 0; i < len(pathKeys)-1; i++ {
		key := pathKeys[i]

		if existing, ok := current[key]; ok {
			if existingMap, ok := existing.(map[string]any); ok {
				current = existingMap
			} else {
				newMap := make(map[string]any)
				current[key] = newMap
				current = newMap
			}
		} else {
			newMap := make(map[string]any)
			current[key] = newMap
			current = newMap
		}
	}

	current[pathKeys[len(pathKeys)-1]] = value
}

// hasPathPrefix reports whether keys equals prefix or lies below it.
func hasPathPrefix(keys, prefix []string) bool {
	return len(keys) >= len(prefix) && slices.Equal(keys[:len(prefix)], prefix)
}

// deepCopyValue copies every nested map[string]any and []any. Other maps and slices stay shared.
func deepCopyValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[key] = deepCopyValue(value)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, value := range typed {
			out[i] = deepCopyValue(value)
		}
		return out
	default:
		return v
	}
}

// parsePath splits a path into keys, e.g. "foo.bar[baz]" into foo, bar, baz. Dots inside brackets
// belong to the key, and empty segments are dropped.
func parsePath(path string) []string {
	var keys []string
	var currentKey strings.Builder
	inBracket := false

	for _, char := range path {
		switch char {
		case '.':
			if !inBracket {
				if currentKey.Len() > 0 {
					keys = append(keys, currentKey.String())
					currentKey.Reset()
				}
			} else {
				currentKey.WriteRune(char)
			}
		case '[':
			inBracket = true
			if currentKey.Len() > 0 {
				keys = append(keys, currentKey.String())
				currentKey.Reset()
			}
		case ']':
			inBracket = false
		default:
			currentKey.WriteRune(char)
		}
	}

	if currentKey.Len() > 0 {
		keys = append(keys, currentKey.String())
	}

	return keys
}

// sensitivePathMatches reports whether path matches pattern segment by segment, with "*" matching
// any one segment. The lengths must be equal.
func sensitivePathMatches(pattern, path string) bool {
	patternKeys := parsePath(pattern)
	pathKeys := parsePath(path)
	if len(patternKeys) != len(pathKeys) {
		return false
	}
	for i, key := range patternKeys {
		if key != "*" && key != pathKeys[i] {
			return false
		}
	}
	return true
}
