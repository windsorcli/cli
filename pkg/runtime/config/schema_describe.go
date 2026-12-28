// The SchemaNode view describes the keys that a loaded schema accepts.
// It provides a walk of the merged schema to one dotted path, with local $ref entries resolved
// and the keys of the composition keywords added. It never returns the default of a sensitive key.

package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Types
// =============================================================================

// SchemaNode describes one key of a schema. Its JSON names are a contract of the CLI.
// Properties holds the declared keys of an object. AdditionalProperties is a SchemaNode for a map
// with free keys, or true for an object that accepts any key. Items describes the entries of an array.
// AnyOf lists the alternative constraints of a key that is not an object.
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
	patterns  []*regexp.Regexp
	truncated bool
}

// schemaDescriber holds the root schema for $ref lookups, and the refs on the current walk branch.
type schemaDescriber struct {
	root   map[string]any
	active map[string]bool
}

// =============================================================================
// Public Methods
// =============================================================================

// DescribeSchema returns the node at path, a dotted path of keys. An empty path gives the root node,
// cut to one level. Any other path gives the node with all of its descendants. A segment matches a
// declared key, or any key of a map. The walk passes through the entries of an array without a
// segment of their own. It returns an error for a path that the schema does not declare.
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

// describe builds the node for schema from its own keys, then from the target of its $ref, then
// from its composition keywords. It keeps every default, so finish must run on the result. A $ref
// that is already on the walk branch, or that has no target, marks the node as truncated.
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

// addRef adds the target of the local $ref of schema to node. The keys beside the $ref win.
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

// lookup returns the schema at a local ref such as "#/$defs/name", or nil when there is none.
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

// describeMapValues sets the node for the free keys of an object. It merges the schema of
// additionalProperties with every patternProperties schema, so that no sensitive marker is lost.
// Without an additionalProperties schema, a free key must match one of the patterns. An object that
// accepts any key and declares none gets true.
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
		if compiled, err := regexp.Compile(pattern); err == nil && !open {
			node.patterns = append(node.patterns, compiled)
		}
		if values == nil {
			values = d.describe(entry)
		} else {
			values.add(d.describe(entry), false)
		}
	}
	switch {
	case values != nil:
		node.AdditionalProperties = values
	case schema["additionalProperties"] == true && schema["properties"] == nil:
		node.AdditionalProperties = true
	}
}

// addBranches adds the keys that allOf, anyOf, oneOf, then and else declare. A branch never changes
// a field that the node already has, because a branch often holds a constraint for one case only.
// An if subschema is a test, not a declaration, so its keys are not added. When anyOf or oneOf
// holds alternatives for a value with no keys, the node lists them in AnyOf.
func (d *schemaDescriber) addBranches(node *SchemaNode, schema map[string]any) {
	for _, keyword := range []string{"then", "else"} {
		if branch, ok := schema[keyword].(map[string]any); ok {
			node.add(d.describe(branch), false)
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
			node.add(described, keyword == "allOf")
			if keyword != "allOf" {
				alternatives = append(alternatives, described)
			}
		}
		node.addAlternatives(alternatives)
	}
}

// fill copies each field of target that n does not have, then adds its keys.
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

// addProperty sets a child, or adds what a second declaration of the same key has.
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

// add merges the keys, entries and markers of other into n, at every depth. It does not copy the
// constraints or the default of other onto a key that n already declares. It takes the required
// lists of other only when required is true.
func (n *SchemaNode) add(other *SchemaNode, required bool) {
	n.Sensitive = n.Sensitive || other.Sensitive
	n.truncated = n.truncated || other.truncated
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

// addAlternatives records the branches of anyOf or oneOf when the node is a single value with no
// constraint of its own. It also sets the type when all branches agree on one.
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

// require records the names of a required list, for finish to mark.
func (n *SchemaNode) require(required any) {
	names, _ := required.([]any)
	for _, raw := range names {
		if name, ok := raw.(string); ok {
			n.required = append(n.required, name)
		}
	}
}

// finish marks the required keys and removes each sensitive default, after the whole tree is
// merged. sensitive is true below a sensitive key. It reports whether the walk stopped early below
// n. In that case n cannot tell which entries of an object or list default are sensitive, so it
// drops the whole default.
func (n *SchemaNode) finish(sensitive bool) bool {
	sensitive = sensitive || n.Sensitive
	for _, name := range n.required {
		if child := n.Properties[name]; child != nil {
			child.Required = true
		}
	}

	truncated := n.truncated
	for _, child := range n.Properties {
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

// child returns the node for one path segment, or nil when the node does not declare it.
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
	return len(n.patterns) == 0 || slices.ContainsFunc(n.patterns, func(pattern *regexp.Regexp) bool {
		return pattern.MatchString(key)
	})
}

// withoutSensitive returns value without the entries that sit at a sensitive key of n.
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

// oneLevel returns a copy of n with its keys, and with nothing below those keys.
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

// unknownSchemaPathError returns the error for a path that the schema does not declare. The hint
// lists the keys of the deepest node that the path reached.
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
