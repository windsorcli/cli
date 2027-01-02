package config

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Typed reads and writes of config values by dotted path, with schema defaults filling gaps on
// read and string conversion on write.

// =============================================================================
// Public Methods
// =============================================================================

// Get returns the value at path, or its schema default, or nil. A partial map has the schema's
// defaults merged under it. Other maps come back as the stored map itself, so don't modify them.
func (c *configHandler) Get(path string) any {
	if path == "" {
		return nil
	}

	pathKeys := parsePath(path)
	if len(pathKeys) == 0 {
		return nil
	}

	value := getValueByPathFromMap(c.data, pathKeys)
	if value == nil {
		return c.schemaDefaultAt(pathKeys)
	}
	if valueMap, ok := value.(map[string]any); ok {
		if defaultMap, ok := c.schemaDefaultAt(pathKeys).(map[string]any); ok {
			return c.deepMerge(deepCopyValue(defaultMap).(map[string]any), valueMap)
		}
	}
	return value
}

// GetString returns the value at key formatted with %v. A missing value gives the first default,
// or "".
func (c *configHandler) GetString(key string, defaultValue ...string) string {
	value := c.Get(key)
	if value == nil {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return ""
	}
	return fmt.Sprintf("%v", value)
}

// GetTerraformBackendType returns terraform.backend.type, else the platform's default, else
// "local". It never defaults to "kubernetes", which needs a live cluster that only init, up or
// bootstrap sets up.
func (c *configHandler) GetTerraformBackendType() string {
	if explicit := c.GetString("terraform.backend.type"); explicit != "" {
		return explicit
	}
	platform := c.GetString("platform")
	if def := DefaultTerraformBackendTypeForPlatform(platform); def != "" && def != "kubernetes" {
		return def
	}
	return "local"
}

// GetInt returns the value at key as an int, parsing numeric strings. A missing value, an
// overflow, or another type (float64 included) gives the first default, or 0.
func (c *configHandler) GetInt(key string, defaultValue ...int) int {
	value := c.Get(key)
	if value == nil {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return 0
	}
	if intValue, ok := value.(int); ok {
		return intValue
	}
	if int64Value, ok := value.(int64); ok {
		maxInt := int64(^uint(0) >> 1)
		minInt := -maxInt - 1
		if int64Value > maxInt || int64Value < minInt {
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return 0
		}
		return int(int64Value)
	}
	if uint64Value, ok := value.(uint64); ok {
		if uint64Value > uint64(^uint(0)>>1) {
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return 0
		}
		return int(uint64Value)
	}
	if uintValue, ok := value.(uint); ok {
		if uintValue > uint(^uint(0)>>1) {
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return 0
		}
		return int(uintValue)
	}
	if strValue, ok := value.(string); ok {
		if intVal, err := strconv.Atoi(strValue); err == nil {
			return intVal
		}
	}
	if len(defaultValue) > 0 {
		return defaultValue[0]
	}
	return 0
}

// GetBool returns the bool at key. The default applies only to a missing value: a non-bool, even
// the string "true", gives false.
func (c *configHandler) GetBool(key string, defaultValue ...bool) bool {
	value := c.Get(key)
	if value == nil {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return false
	}
	if boolValue, ok := value.(bool); ok {
		return boolValue
	}
	return false
}

// GetStringSlice returns the list at key, formatting non-string items with %v. The default applies
// only to a missing value: a value that isn't a list gives an empty slice.
func (c *configHandler) GetStringSlice(key string, defaultValue ...[]string) []string {
	value := c.Get(key)
	if value == nil {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return []string{}
	}
	if strSlice, ok := value.([]string); ok {
		return strSlice
	}
	if interfaceSlice, ok := value.([]any); ok {
		strSlice := make([]string, 0, len(interfaceSlice))
		for _, v := range interfaceSlice {
			if str, ok := v.(string); ok {
				strSlice = append(strSlice, str)
			} else {
				strSlice = append(strSlice, fmt.Sprintf("%v", v))
			}
		}
		return strSlice
	}
	return []string{}
}

// GetStringMap returns the map at key with its values formatted as strings. The default applies
// only to a missing value: a value that isn't a map gives an empty map.
func (c *configHandler) GetStringMap(key string, defaultValue ...map[string]string) map[string]string {
	value := c.Get(key)
	if value == nil {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return map[string]string{}
	}
	if strMap, ok := value.(map[string]string); ok {
		return strMap
	}
	if interfaceMap, ok := value.(map[string]any); ok {
		strMap := make(map[string]string, len(interfaceMap))
		for k, v := range interfaceMap {
			if str, ok := v.(string); ok {
				strMap[k] = str
			} else {
				strMap[k] = fmt.Sprintf("%v", v)
			}
		}
		return strMap
	}
	if interfaceMap, ok := value.(map[any]any); ok {
		strMap := make(map[string]string)
		for k, v := range interfaceMap {
			if strKey, ok := k.(string); ok {
				if strVal, ok := v.(string); ok {
					strMap[strKey] = strVal
				} else {
					strMap[strKey] = fmt.Sprintf("%v", v)
				}
			}
		}
		return strMap
	}
	return map[string]string{}
}

// Set stores value at path in memory, converting strings to the schema's type or by pattern.
// SaveConfig persists it, and a nil on a top-level key deletes that key. It doesn't validate,
// since a run of Sets can pass through invalid states, so call ValidateContextValues afterwards.
func (c *configHandler) Set(path string, value any) error {
	if path == "" {
		return fmt.Errorf("path cannot be empty")
	}
	if strings.Contains(path, "..") || strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") {
		return fmt.Errorf("invalid path format: %s", path)
	}

	pathKeys := parsePath(path)
	convertedValue := c.convertForPath(pathKeys, value)
	setValueInMap(c.data, pathKeys, convertedValue)
	c.recordStringSet(pathKeys, value, convertedValue)

	if convertedValue == nil && len(pathKeys) == 1 {
		delete(c.pendingOverrides, pathKeys[0])
		if c.pendingDeletes == nil {
			c.pendingDeletes = map[string]bool{}
		}
		c.pendingDeletes[pathKeys[0]] = true
		return nil
	}

	delete(c.pendingDeletes, pathKeys[0])
	if c.pendingOverrides == nil {
		c.pendingOverrides = map[string]any{}
	}
	setValueInMap(c.pendingOverrides, pathKeys, convertedValue)
	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// schemaDefaultAt returns the schema default at pathKeys, or nil. Errors reading the defaults are
// ignored.
func (c *configHandler) schemaDefaultAt(pathKeys []string) any {
	if c.schemaValidator == nil || c.schemaValidator.Schema == nil {
		return nil
	}
	defaults, err := c.schemaValidator.GetSchemaDefaults()
	if err != nil || defaults == nil {
		return nil
	}
	topLevelDefault, exists := defaults[pathKeys[0]]
	if !exists {
		return nil
	}
	if len(pathKeys) == 1 {
		return topLevelDefault
	}
	if defaultMap, ok := topLevelDefault.(map[string]any); ok {
		return getValueByPathFromMap(defaultMap, pathKeys[1:])
	}
	if interfaceMap, ok := topLevelDefault.(map[any]any); ok {
		return getValueByPathFromMap(c.convertInterfaceMap(interfaceMap), pathKeys[1:])
	}
	return nil
}

// convertForPath converts a string to the schema type at pathKeys, falling back to a guess by
// pattern if there's no type or the string doesn't parse. Non-strings pass through.
func (c *configHandler) convertForPath(pathKeys []string, value any) any {
	str, ok := value.(string)
	if !ok {
		return value
	}
	if expectedType := c.schemaTypeAt(pathKeys); expectedType != "" {
		if convertedValue := c.convertStringToType(str, expectedType); convertedValue != nil {
			return convertedValue
		}
	}
	return c.convertStringByPattern(str)
}

// schemaTypeAt returns the schema type at pathKeys, or "". Unnamed keys use additionalProperties,
// and a type list counts only if it has exactly one type besides "null".
func (c *configHandler) schemaTypeAt(pathKeys []string) string {
	if c.schemaValidator == nil || c.schemaValidator.Schema == nil || len(pathKeys) == 0 {
		return ""
	}
	node := c.schemaValidator.Schema
	for _, key := range pathKeys {
		properties, _ := node["properties"].(map[string]any)
		if child, ok := properties[key].(map[string]any); ok {
			node = child
			continue
		}
		if child, ok := node["additionalProperties"].(map[string]any); ok {
			node = child
			continue
		}
		return ""
	}
	switch declared := node["type"].(type) {
	case string:
		return declared
	case []any:
		found := ""
		for _, t := range declared {
			name, ok := t.(string)
			if !ok || name == "null" {
				continue
			}
			if found != "" {
				return ""
			}
			found = name
		}
		return found
	}
	return ""
}

// recordStringSet remembers the string that Set converted, and forgets records at or below
// pathKeys, which this Set overwrites.
func (c *configHandler) recordStringSet(pathKeys []string, raw any, applied any) {
	for key, record := range c.stringSets {
		if hasPathPrefix(record.keys, pathKeys) {
			delete(c.stringSets, key)
		}
	}
	str, ok := raw.(string)
	if !ok {
		return
	}
	if c.stringSets == nil {
		c.stringSets = map[string]stringSet{}
	}
	c.stringSets[strings.Join(pathKeys, "\x00")] = stringSet{keys: slices.Clone(pathKeys), raw: str, applied: applied}
}

// reconvertStringSets converts the recorded strings again after a schema load, and marks changed
// values for the next SaveConfig. Records whose value has since changed by other means are dropped.
func (c *configHandler) reconvertStringSets() {
	for key, record := range c.stringSets {
		if !reflect.DeepEqual(getValueByPathFromMap(c.data, record.keys), record.applied) {
			delete(c.stringSets, key)
			continue
		}
		converted := c.convertForPath(record.keys, record.raw)
		if reflect.DeepEqual(converted, record.applied) {
			continue
		}
		setValueInMap(c.data, record.keys, converted)
		delete(c.pendingDeletes, record.keys[0])
		if c.pendingOverrides == nil {
			c.pendingOverrides = map[string]any{}
		}
		setValueInMap(c.pendingOverrides, record.keys, converted)
		record.applied = converted
		c.stringSets[key] = record
	}
}

// convertStringToType parses str as the JSON schema type, returning nil if it can't or if the type
// isn't boolean, integer, number or string.
func (c *configHandler) convertStringToType(str, expectedType string) any {
	switch expectedType {
	case "boolean":
		switch strings.ToLower(str) {
		case "true":
			return true
		case "false":
			return false
		}
	case "integer":
		if intVal, err := strconv.Atoi(str); err == nil {
			return intVal
		}
	case "number":
		if floatVal, err := strconv.ParseFloat(str, 64); err == nil {
			return floatVal
		}
	case "string":
		return str
	}
	return nil
}

// convertStringByPattern guesses a bool, int or float from str, else returns it unchanged. Watch
// out for strings that only look numeric, such as "007" or "1.10".
func (c *configHandler) convertStringByPattern(str string) any {
	switch strings.ToLower(str) {
	case "true":
		return true
	case "false":
		return false
	}

	if intVal, err := strconv.Atoi(str); err == nil {
		return intVal
	}

	if floatVal, err := strconv.ParseFloat(str, 64); err == nil {
		return floatVal
	}

	return str
}
