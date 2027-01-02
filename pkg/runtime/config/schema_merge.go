package config

import (
	"maps"
	"reflect"
)

// Merging of schema fragments. Properties and required lists are unioned, item schemas merge
// recursively, and bounds, enums and closed objects resolve to the stricter side in any load order.
// Everything else, default and pattern included, comes from whichever fragment loaded last.

// =============================================================================
// Private Methods
// =============================================================================

// mergeSchema returns base with overlay merged over it. Keywords it has no rule for, allOf and
// patternProperties among them, are replaced whole.
func (sv *SchemaValidator) mergeSchema(base, overlay map[string]any) map[string]any {
	merged := make(map[string]any)

	for k, v := range base {
		merged[k] = v
	}

	for k, v := range overlay {
		switch k {
		case "properties":
			merged[k] = sv.mergeProperties(base["properties"], v)
		case "required":
			merged[k] = sv.mergeRequired(base["required"], v)
		case "items":
			merged[k] = sv.mergeItemsSchema(base["items"], v)
		case "enum":
			sv.mergeEnum(merged, base["enum"], v)
		default:
			merged[k] = sv.mergeKeyword(k, base, v)
		}
	}

	return merged
}

// mergeProperties unions two property maps, merging a property both declare. If the two declare
// different types, the overlay's definition replaces the base's.
func (sv *SchemaValidator) mergeProperties(base, overlay any) map[string]any {
	merged := make(map[string]any)

	baseProps, ok := base.(map[string]any)
	if ok {
		maps.Copy(merged, baseProps)
	}

	overlayProps, ok := overlay.(map[string]any)
	if !ok {
		return merged
	}

	for k, overlayProp := range overlayProps {
		overlayPropMap, ok := overlayProp.(map[string]any)
		if !ok {
			merged[k] = overlayProp
			continue
		}

		basePropMap, ok := merged[k].(map[string]any)
		if !ok {
			merged[k] = overlayPropMap
			continue
		}

		if typesConflict(basePropMap, overlayPropMap) {
			merged[k] = overlayPropMap
			continue
		}

		merged[k] = sv.mergeSchema(basePropMap, overlayPropMap)
	}

	return merged
}

// mergeItemsSchema merges two item schemas, with the overlay replacing base if their types differ.
// An overlay that isn't an object, such as items: false, is ignored.
func (sv *SchemaValidator) mergeItemsSchema(base, overlay any) map[string]any {
	overlayItems, ok := overlay.(map[string]any)
	if !ok {
		if baseItems, ok := base.(map[string]any); ok {
			return baseItems
		}
		return make(map[string]any)
	}

	baseItems, ok := base.(map[string]any)
	if !ok {
		return overlayItems
	}

	if typesConflict(baseItems, overlayItems) {
		return overlayItems
	}

	return sv.mergeSchema(baseItems, overlayItems)
}

// mergeRequired unions two required lists, keeping first-seen order. Non-string entries are
// dropped.
func (sv *SchemaValidator) mergeRequired(base, overlay any) []any {
	requiredMap := make(map[string]bool)
	var merged []any

	if baseSlice, ok := base.([]any); ok {
		for _, req := range baseSlice {
			if reqStr, ok := req.(string); ok {
				if !requiredMap[reqStr] {
					requiredMap[reqStr] = true
					merged = append(merged, req)
				}
			}
		}
	}

	if overlaySlice, ok := overlay.([]any); ok {
		for _, req := range overlaySlice {
			if reqStr, ok := req.(string); ok {
				if !requiredMap[reqStr] {
					requiredMap[reqStr] = true
					merged = append(merged, req)
				}
			}
		}
	}

	return merged
}

// mergeKeyword resolves one keyword: additionalProperties false beats everything and a schema
// beats true, and the tighter min or max bound wins. Anything else takes the overlay.
func (sv *SchemaValidator) mergeKeyword(key string, base map[string]any, overlayVal any) any {
	baseVal, ok := base[key]
	if !ok {
		return overlayVal
	}

	switch key {
	case "additionalProperties":
		if baseVal == false || overlayVal == false {
			return false
		}
		baseMap, baseIsMap := baseVal.(map[string]any)
		overlayMap, overlayIsMap := overlayVal.(map[string]any)
		switch {
		case baseIsMap && overlayIsMap:
			return sv.mergeSchema(baseMap, overlayMap)
		case baseIsMap:
			return baseMap
		case overlayIsMap:
			return overlayMap
		default:
			return overlayVal
		}
	case "minimum", "exclusiveMinimum", "minLength", "minItems", "minProperties":
		return tighterBound(baseVal, overlayVal, true)
	case "maximum", "exclusiveMaximum", "maxLength", "maxItems", "maxProperties":
		return tighterBound(baseVal, overlayVal, false)
	default:
		return overlayVal
	}
}

// mergeEnum writes the intersection of two enums into merged. If nothing is common it sets "not:
// {}" instead, since the validator ignores an empty enum and would allow any value.
func (sv *SchemaValidator) mergeEnum(merged map[string]any, base, overlay any) {
	intersection := intersectEnum(base, overlay)
	if slice, ok := intersection.([]any); ok && len(slice) == 0 {
		delete(merged, "enum")
		merged["not"] = map[string]any{}
		return
	}
	merged["enum"] = intersection
}

// =============================================================================
// Helpers
// =============================================================================

// typesConflict reports whether both sides declare a string type and the two differ.
func typesConflict(base, overlay map[string]any) bool {
	baseType, baseOk := base["type"].(string)
	overlayType, overlayOk := overlay["type"].(string)
	return baseOk && overlayOk && baseType != overlayType
}

// tighterBound returns the larger bound if keepLarger is set, else the smaller, with its original
// numeric type. It returns overlay if either side isn't a number.
func tighterBound(base, overlay any, keepLarger bool) any {
	bv, bok := numericValue(base)
	ov, ook := numericValue(overlay)
	if !bok || !ook {
		return overlay
	}
	if keepLarger {
		if bv >= ov {
			return base
		}
		return overlay
	}
	if bv <= ov {
		return base
	}
	return overlay
}

// intersectEnum returns the members both enums share, in base order and never nil. If either side
// isn't a list it returns overlay.
func intersectEnum(base, overlay any) any {
	baseSlice, bok := base.([]any)
	overlaySlice, ook := overlay.([]any)
	if !bok || !ook {
		return overlay
	}
	merged := []any{}
	for _, b := range baseSlice {
		for _, o := range overlaySlice {
			if enumEqual(b, o) {
				merged = append(merged, b)
				break
			}
		}
	}
	return merged
}

// enumEqual compares enum members, treating 1 and 1.0 as equal.
func enumEqual(a, b any) bool {
	if av, aok := numericValue(a); aok {
		if bv, bok := numericValue(b); bok {
			return av == bv
		}
	}
	return reflect.DeepEqual(a, b)
}

// numericValue converts any Go integer or float to float64, since the YAML decoder varies the
// kind.
func numericValue(v any) (float64, bool) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		return rv.Float(), true
	default:
		return 0, false
	}
}
