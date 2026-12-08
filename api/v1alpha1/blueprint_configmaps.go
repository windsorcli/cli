// The BlueprintConfigMaps type is the top-level configMaps: field of a blueprint.
// It provides a YAML reader for the new form, where each entry puts its keys under data.
// It also reads the deprecated flat form, where each entry is a map of strings.
// IsFlatConfigMapEntry tells the two forms apart, so a consumer can warn about the flat form.

package v1alpha1

import (
	"fmt"
	"maps"
	"slices"
)

// =============================================================================
// Types
// =============================================================================

// BlueprintConfigMaps maps each top-level ConfigMap name to its data.
type BlueprintConfigMaps map[string]map[string]string

// topLevelConfigMap is one top-level entry, read from the flat form or from the new form.
type topLevelConfigMap map[string]string

// =============================================================================
// Public Methods
// =============================================================================

// UnmarshalYAML reads each entry in the flat form or in the new form, as IsFlatConfigMapEntry selects.
// A new-form entry takes only data. It returns an error for files, input, or namespaces, which only a
// flux system ConfigMap takes, and for any other key.
func (c *BlueprintConfigMaps) UnmarshalYAML(unmarshal func(any) error) error {
	var raw map[string]map[string]any
	if err := unmarshal(&raw); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		if IsFlatConfigMapEntry(raw[name]) {
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(raw[name])) {
			switch key {
			case "data":
			case "files", "input", "namespaces":
				return fmt.Errorf("top-level ConfigMap %q cannot have %s; declare it under a flux system to use %s", name, key, key)
			default:
				return fmt.Errorf("top-level ConfigMap %q has the unknown key %q; put each key under data", name, key)
			}
		}
	}
	var entries map[string]topLevelConfigMap
	if err := unmarshal(&entries); err != nil {
		return err
	}
	if entries == nil {
		*c = nil
		return nil
	}
	result := make(BlueprintConfigMaps, len(entries))
	for name, entry := range entries {
		result[name] = entry
	}
	*c = result
	return nil
}

// UnmarshalYAML reads the entry as a flat map of strings when IsFlatConfigMapEntry is true.
// Otherwise it reads the data map. An entry with no data gives an empty map.
func (e *topLevelConfigMap) UnmarshalYAML(unmarshal func(any) error) error {
	var raw map[string]any
	if err := unmarshal(&raw); err != nil {
		return err
	}
	if IsFlatConfigMapEntry(raw) {
		var flat map[string]string
		if err := unmarshal(&flat); err != nil {
			return err
		}
		*e = flat
		return nil
	}
	var entry struct {
		Data map[string]string `yaml:"data"`
	}
	if err := unmarshal(&entry); err != nil {
		return err
	}
	if entry.Data == nil {
		entry.Data = map[string]string{}
	}
	*e = entry.Data
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// IsFlatConfigMapEntry reports whether a raw top-level entry uses the deprecated flat form.
// An entry is flat when it has at least one key and no value is a map or a list. An entry with
// only an empty data key uses the new form.
func IsFlatConfigMapEntry(entry map[string]any) bool {
	if len(entry) == 0 {
		return false
	}
	if value, ok := entry["data"]; ok && value == nil && len(entry) == 1 {
		return false
	}
	for _, value := range entry {
		switch value.(type) {
		case map[string]any, []any:
			return false
		}
	}
	return true
}
