// Describes the keys a schema accepts at a dotted path, as shown by `windsor show schema`. Defaults
// of sensitive keys are never returned.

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

// schemaDescriber holds the state of one walk: the root for refs, and the refs being expanded.
type schemaDescriber struct {
	root   map[string]any
	active map[string]bool
}

// =============================================================================
// Public Methods
// =============================================================================

// DescribeSchema returns the node at a dotted path. An empty path returns just the top-level keys,
// without their children. It errors on a path the schema doesn't declare.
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

// describe builds the node for schema. Sensitive defaults are still there until finish runs.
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

// addRef merges in the target of a local $ref, with keys beside the $ref winning. A cyclic or
// unresolvable ref marks the node truncated.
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

// lookup returns the schema at a pointer such as "#/$defs/name". It returns nil for anything else,
// including refs outside the document.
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

// describeMapValues sets what free keys look like, from additionalProperties and
// patternProperties. A plain "additionalProperties: true" only shows when there are no declared
// properties.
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

// addBranches adds keys from allOf, anyOf, oneOf, then and else, skipping the if test itself. Only
// an unconditional allOf branch adds to this node's required list.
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

// fill copies from target whatever n doesn't set, then merges target's keys.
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

// addProperty adds a key, or merges it into an existing declaration of the same name.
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

// add merges other's keys and markers into n. Constraints like type and enum are left as n has
// them, and other's required list counts only if required is set.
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

// addAlternatives records anyOf or oneOf choices for a scalar value. It does nothing if n already
// has an enum, const or pattern, or if any choice is an object, a list or unconstrained.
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

// require records the names in a required list.
func (n *SchemaNode) require(required any) {
	names, _ := required.([]any)
	for _, raw := range names {
		if name, ok := raw.(string); ok {
			n.required = append(n.required, name)
		}
	}
}

// finish marks required keys and strips sensitive defaults. It returns true if a ref couldn't be
// expanded, in which case object and list defaults are dropped, as they may hide a secret.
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

// child returns the node for one path segment, looking through list items, or nil.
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

// matches reports whether key can be a free key of n. A closed object with patterns only accepts
// keys that match one.
func (n *SchemaNode) matches(key string) bool {
	return n.open || len(n.patterns) == 0 || slices.ContainsFunc(n.patterns, func(pattern patternNode) bool {
		return pattern.key.MatchString(key)
	})
}

// withoutSensitive returns value minus the entries the schema marks sensitive. Entries the schema
// doesn't declare are kept.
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

// either merges two cases where only one applies, without changing a or b. Type, pattern and anyOf
// survive only if both agree, default unless they conflict, and enum values are unioned.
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

// values returns the const or enum values of n, or nil when it has neither.
func (n *SchemaNode) values() []any {
	if n.Const != nil {
		return []any{n.Const}
	}
	return n.Enum
}

// unknownSchemaPathError lists the keys at the deepest node the path reached, looking into list
// items.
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
