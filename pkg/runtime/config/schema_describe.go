// SchemaNode describes the keys that a schema accepts at a dotted path.
// It never returns the default of a sensitive key.

package config

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Types
// =============================================================================

// SchemaNode describes one schema key. Its JSON names are a CLI contract.
type SchemaNode struct {
	Type                 any                    `json:"type,omitempty" yaml:"type,omitempty"`
	Description          string                 `json:"description,omitempty" yaml:"description,omitempty"`
	Default              any                    `json:"default,omitempty" yaml:"default,omitempty"`
	Enum                 []any                  `json:"enum,omitempty" yaml:"enum,omitempty"`
	Const                any                    `json:"const,omitempty" yaml:"const,omitempty"`
	Pattern              string                 `json:"pattern,omitempty" yaml:"pattern,omitempty"`
	AnyOf                []*SchemaNode          `json:"anyOf,omitempty" yaml:"anyOf,omitempty"`
	Required             bool                   `json:"required,omitempty" yaml:"required,omitempty"`
	Sensitive            bool                   `json:"sensitive,omitempty" yaml:"sensitive,omitempty"`
	Deprecated           bool                   `json:"deprecated,omitempty" yaml:"deprecated,omitempty"`
	Properties           map[string]*SchemaNode `json:"properties,omitempty" yaml:"properties,omitempty"`
	AdditionalProperties any                    `json:"additionalProperties,omitempty" yaml:"additionalProperties,omitempty"`
	Items                *SchemaNode            `json:"items,omitempty" yaml:"items,omitempty"`

	required  []string
	patterns  []patternNode
	open      bool
	truncated bool
}

// patternNode is one patternProperties entry.
type patternNode struct {
	key  *regexp.Regexp
	node *SchemaNode
}

// schemaDescriber holds the state of one walk.
type schemaDescriber struct {
	root   map[string]any
	active map[string]bool
}

// =============================================================================
// Public Methods
// =============================================================================

// DescribeSchema returns the node at a dotted path. An empty path returns the top level only.
// It fails for a path that the schema does not declare.
func DescribeSchema(schema map[string]any, path string) (*SchemaNode, error) {
	describer := &schemaDescriber{root: schema, active: map[string]bool{}}
	node := describer.describe(schema)
	node.finish(false)
	if path == "" {
		return node.oneLevel(), nil
	}

	keys := parsePath(path)
	if len(keys) == 0 {
		return nil, unknownSchemaPathError(path, "", node)
	}
	var walked []string
	for _, key := range keys {
		child := node.child(key)
		if child == nil {
			return nil, unknownSchemaPathError(path, strings.Join(walked, "."), node)
		}
		node = child
		walked = append(walked, key)
	}
	return node, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// describe builds the node for schema. Call finish on the result to remove sensitive defaults.
func (d *schemaDescriber) describe(schema map[string]any) *SchemaNode {
	node := &SchemaNode{
		Type:       schema["type"],
		Default:    schema["default"],
		Const:      schema["const"],
		Sensitive:  schema["sensitive"] == true,
		Deprecated: schema["deprecated"] == true,
	}
	node.Description, _ = schema["description"].(string)
	node.Pattern, _ = schema["pattern"].(string)
	node.Enum, _ = schema["enum"].([]any)
	node.require(schema["required"])

	properties, _ := schema["properties"].(map[string]any)
	for name, raw := range properties {
		if child, ok := raw.(map[string]any); ok {
			node.addProperty(name, d.describe(child), true)
		}
	}
	d.describeMapValues(node, schema)
	if items, ok := schema["items"].(map[string]any); ok {
		node.Items = d.describe(items)
	}
	d.addRef(node, schema)
	d.addBranches(node, schema)
	return node
}

// addRef adds the target of a local $ref. The keys beside the $ref win.
func (d *schemaDescriber) addRef(node *SchemaNode, schema map[string]any) {
	ref, ok := schema["$ref"].(string)
	if !ok {
		return
	}
	target := d.lookup(ref)
	if target == nil || d.active[ref] {
		node.truncated = true
		return
	}
	d.active[ref] = true
	defer delete(d.active, ref)
	node.fill(d.describe(target))
}

// lookup returns the schema at a ref such as "#/$defs/name", or nil.
func (d *schemaDescriber) lookup(ref string) map[string]any {
	pointer, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil
	}
	node := d.root
	for _, segment := range strings.Split(pointer, "/") {
		segment = strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
		if node, ok = node[segment].(map[string]any); !ok {
			return nil
		}
	}
	return node
}

// describeMapValues sets the node for the free keys of an object.
func (d *schemaDescriber) describeMapValues(node *SchemaNode, schema map[string]any) {
	var values *SchemaNode
	raw, open := schema["additionalProperties"].(map[string]any)
	if open {
		values = d.describe(raw)
	}
	patterns, _ := schema["patternProperties"].(map[string]any)
	for _, pattern := range slices.Sorted(maps.Keys(patterns)) {
		entry, ok := patterns[pattern].(map[string]any)
		if !ok {
			continue
		}
		if compiled, err := regexp.Compile(pattern); err == nil {
			node.patterns = append(node.patterns, patternNode{compiled, d.describe(entry)})
		}
		if values == nil {
			values = d.describe(entry)
		} else {
			values.add(d.describe(entry), false)
		}
	}
	node.open = open || schema["additionalProperties"] == true
	switch {
	case values != nil:
		node.AdditionalProperties = values
	case schema["additionalProperties"] == true && schema["properties"] == nil:
		node.AdditionalProperties = true
	}
}

// addBranches adds the keys of allOf, anyOf, oneOf, then and else. It skips if, which is a test.
func (d *schemaDescriber) addBranches(node *SchemaNode, schema map[string]any) {
	var cases []*SchemaNode
	for _, keyword := range []string{"then", "else"} {
		if branch, ok := schema[keyword].(map[string]any); ok {
			cases = append(cases, d.describe(branch))
		}
	}
	for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
		branches, _ := schema[keyword].([]any)
		var alternatives []*SchemaNode
		for _, raw := range branches {
			branch, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			described := d.describe(branch)
			switch {
			case keyword != "allOf":
				alternatives = append(alternatives, described)
				cases = append(cases, described)
			case branch["if"] != nil:
				cases = append(cases, described)
			default:
				node.add(described, true)
			}
		}
		node.addAlternatives(alternatives)
	}
	if len(cases) > 0 {
		merged := cases[0]
		for _, other := range cases[1:] {
			merged = either(merged, other)
		}
		node.add(merged, false)
	}
}

// fill copies the fields that n does not have from target.
func (n *SchemaNode) fill(target *SchemaNode) {
	if n.Type == nil {
		n.Type = target.Type
	}
	if n.Description == "" {
		n.Description = target.Description
	}
	if n.Default == nil {
		n.Default = target.Default
	}
	if n.Const == nil {
		n.Const = target.Const
	}
	if n.Pattern == "" {
		n.Pattern = target.Pattern
	}
	if n.Enum == nil {
		n.Enum = target.Enum
	}
	if n.AnyOf == nil {
		n.AnyOf = target.AnyOf
	}
	n.Deprecated = n.Deprecated || target.Deprecated
	n.add(target, true)
}

// addProperty adds a key, or merges a second declaration of it.
func (n *SchemaNode) addProperty(name string, child *SchemaNode, required bool) {
	if existing, ok := n.Properties[name]; ok {
		existing.add(child, required)
		return
	}
	if n.Properties == nil {
		n.Properties = map[string]*SchemaNode{}
	}
	n.Properties[name] = child
}

// add merges the keys and markers of other into n. The constraints that n has stay.
func (n *SchemaNode) add(other *SchemaNode, required bool) {
	n.Sensitive = n.Sensitive || other.Sensitive
	n.truncated = n.truncated || other.truncated
	n.open = n.open || other.open
	n.patterns = append(n.patterns, other.patterns...)
	if required {
		n.required = append(n.required, other.required...)
	}
	for name, child := range other.Properties {
		n.addProperty(name, child, required)
	}
	switch values := other.AdditionalProperties.(type) {
	case *SchemaNode:
		if existing, ok := n.AdditionalProperties.(*SchemaNode); ok {
			existing.add(values, required)
		} else {
			n.AdditionalProperties = values
		}
	case bool:
		if n.AdditionalProperties == nil {
			n.AdditionalProperties = values
		}
	}
	switch {
	case other.Items == nil:
	case n.Items == nil:
		n.Items = other.Items
	default:
		n.Items.add(other.Items, required)
	}
}

// addAlternatives records the anyOf or oneOf choices of a single value.
func (n *SchemaNode) addAlternatives(alternatives []*SchemaNode) {
	if len(alternatives) == 0 || n.Enum != nil || n.Pattern != "" || n.Const != nil {
		return
	}
	var constraints []*SchemaNode
	types := map[string]bool{}
	for _, alternative := range alternatives {
		if alternative.Properties != nil || alternative.Items != nil {
			return
		}
		if name, ok := alternative.Type.(string); ok {
			types[name] = true
		}
		if alternative.Type != nil || alternative.Enum != nil || alternative.Pattern != "" || alternative.Const != nil {
			constraints = append(constraints, alternative)
		}
	}
	if len(constraints) != len(alternatives) {
		return
	}
	n.AnyOf = constraints
	if n.Type == nil && len(types) == 1 {
		for name := range types {
			n.Type = name
		}
	}
}

// require records a required list.
func (n *SchemaNode) require(required any) {
	names, _ := required.([]any)
	for _, raw := range names {
		if name, ok := raw.(string); ok {
			n.required = append(n.required, name)
		}
	}
}

// finish marks required keys and removes sensitive defaults. It returns true when a ref cycle cut
// the walk. Then it cannot find all sensitive entries, so it drops object and list defaults.
func (n *SchemaNode) finish(sensitive bool) bool {
	sensitive = sensitive || n.Sensitive
	for _, name := range n.required {
		if child := n.Properties[name]; child != nil {
			child.Required = true
		}
	}

	truncated := n.truncated
	for name, child := range n.Properties {
		for _, pattern := range n.patterns {
			if pattern.key.MatchString(name) {
				child.add(pattern.node, false)
			}
		}
		truncated = child.finish(sensitive) || truncated
	}
	if values, ok := n.AdditionalProperties.(*SchemaNode); ok {
		truncated = values.finish(sensitive) || truncated
	}
	if n.Items != nil {
		truncated = n.Items.finish(sensitive) || truncated
	}
	for _, alternative := range n.AnyOf {
		truncated = alternative.finish(sensitive) || truncated
	}

	switch n.Default.(type) {
	case map[string]any, []any:
		if truncated {
			n.Default = nil
		}
	}
	if sensitive {
		n.Default = nil
	}
	if n.Default != nil {
		n.Default = n.withoutSensitive(n.Default)
	}
	return truncated
}

// child returns the node for one path segment, or nil.
func (n *SchemaNode) child(key string) *SchemaNode {
	if child, ok := n.Properties[key]; ok {
		return child
	}
	if values, ok := n.AdditionalProperties.(*SchemaNode); ok && n.matches(key) {
		return values
	}
	if n.Items != nil {
		return n.Items.child(key)
	}
	return nil
}

// matches reports whether key can be a free key of n.
func (n *SchemaNode) matches(key string) bool {
	return n.open || len(n.patterns) == 0 || slices.ContainsFunc(n.patterns, func(pattern patternNode) bool {
		return pattern.key.MatchString(key)
	})
}

// withoutSensitive returns value without its sensitive entries.
func (n *SchemaNode) withoutSensitive(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, entry := range typed {
			child := n.child(key)
			if child == nil {
				out[key] = entry
			} else if !child.Sensitive {
				out[key] = child.withoutSensitive(entry)
			}
		}
		return out
	case []any:
		if n.Items == nil {
			return typed
		}
		if n.Items.Sensitive {
			return nil
		}
		out := make([]any, len(typed))
		for i, entry := range typed {
			out[i] = n.Items.withoutSensitive(entry)
		}
		return out
	}
	return value
}

// oneLevel returns a copy of n with only its direct keys.
func (n *SchemaNode) oneLevel() *SchemaNode {
	out := *n
	out.Items = nil
	if _, ok := out.AdditionalProperties.(*SchemaNode); ok {
		out.AdditionalProperties = nil
	}
	out.Properties = nil
	for name, child := range n.Properties {
		leaf := *child
		leaf.Properties, leaf.Items = nil, nil
		if _, ok := leaf.AdditionalProperties.(*SchemaNode); ok {
			leaf.AdditionalProperties = nil
		}
		out.addProperty(name, &leaf, false)
	}
	return &out
}

// =============================================================================
// Helpers
// =============================================================================

// either merges two cases of a schema, only one of which applies. A constraint stays only when it
// is true for both cases. It does not change a or b.
func either(a, b *SchemaNode) *SchemaNode {
	out := *a
	if !reflect.DeepEqual(a.Type, b.Type) {
		out.Type = nil
	}
	if a.Pattern != b.Pattern {
		out.Pattern = ""
	}
	if !reflect.DeepEqual(a.AnyOf, b.AnyOf) {
		out.AnyOf = nil
	}
	switch {
	case a.Default == nil:
		out.Default = b.Default
	case b.Default != nil && !reflect.DeepEqual(a.Default, b.Default):
		out.Default = nil
	}
	out.Const, out.Enum = nil, nil
	if first, second := a.values(), b.values(); first != nil && second != nil {
		all := slices.Clone(first)
		for _, value := range second {
			if !slices.ContainsFunc(all, func(seen any) bool { return reflect.DeepEqual(seen, value) }) {
				all = append(all, value)
			}
		}
		if len(all) == 1 {
			out.Const = all[0]
		} else {
			out.Enum = all
		}
	}

	out.Sensitive = a.Sensitive || b.Sensitive
	out.open = a.open || b.open
	out.truncated = a.truncated || b.truncated
	out.patterns = slices.Concat(a.patterns, b.patterns)
	out.Properties = maps.Clone(a.Properties)
	for name, child := range b.Properties {
		if out.Properties == nil {
			out.Properties = map[string]*SchemaNode{}
		}
		if existing, ok := out.Properties[name]; ok {
			child = either(existing, child)
		}
		out.Properties[name] = child
	}
	if values, ok := b.AdditionalProperties.(*SchemaNode); ok {
		if existing, ok := a.AdditionalProperties.(*SchemaNode); ok {
			values = either(existing, values)
		}
		out.AdditionalProperties = values
	} else if out.AdditionalProperties == nil {
		out.AdditionalProperties = b.AdditionalProperties
	}
	switch {
	case a.Items == nil:
		out.Items = b.Items
	case b.Items != nil:
		out.Items = either(a.Items, b.Items)
	}
	return &out
}

// values returns the const or enum values of n, or nil when n has neither.
func (n *SchemaNode) values() []any {
	if n.Const != nil {
		return []any{n.Const}
	}
	return n.Enum
}

// unknownSchemaPathError lists the keys at the deepest node that path reached.
func unknownSchemaPathError(path, parent string, node *SchemaNode) error {
	for node.Properties == nil && node.Items != nil {
		node = node.Items
	}
	location := "at the top level"
	command := "windsor show schema"
	if parent != "" {
		location = "under " + parent
		command += " " + parent
	}
	hint := fmt.Sprintf("Run '%s' to see the keys %s.", command, location)
	if len(node.Properties) > 0 {
		hint = fmt.Sprintf("The keys %s are: %s.", location, strings.Join(slices.Sorted(maps.Keys(node.Properties)), ", "))
	}
	return werror.New(fmt.Sprintf("The schema does not declare %q.", path), hint, nil)
}
