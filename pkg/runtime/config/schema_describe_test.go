package config_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Setup
// =============================================================================

const describeSchemaFixture = `
$defs:
  host:
    type: string
    pattern: ^[a-z]+$
  loop:
    type: object
    properties:
      next:
        $ref: '#/$defs/loop'
type: object
required: [name]
properties:
  name:
    $ref: '#/$defs/host'
    description: Name of the context.
  replicas:
    type: integer
    default: 0
  debug:
    type: boolean
    default: false
  zone:
    default: utc
    anyOf:
      - type: string
        enum: [utc, browser]
      - type: string
        pattern: ^[A-Z]
  cluster:
    type: object
    default:
      token: hunter2
      size: 3
      nodes:
        a:
          password: hunter3
          board: pi
    properties:
      size:
        type: integer
      token:
        type: string
        sensitive: true
        default: hunter2
      nodes:
        type: object
        additionalProperties:
          type: object
          required: [board]
          properties:
            board:
              type: string
            password:
              type: string
              sensitive: true
              default: hunter3
  mirrors:
    type: array
    default:
      - host: a
        key: hunter4
    items:
      type: object
      properties:
        host:
          $ref: '#/$defs/host'
        key:
          type: string
          sensitive: true
  vault:
    type: object
    sensitive: true
    default:
      key: hunter5
    properties:
      key:
        type: string
        default: hunter5
  env:
    type: object
    additionalProperties: true
  tree:
    $ref: '#/$defs/loop'
allOf:
  - if:
      properties:
        unlisted:
          type: string
    then:
      properties:
        cluster:
          properties:
            driver:
              type: string
              enum: [talos]
            size:
              type: string
  - required: [debug]
`

// describeFixture parses a YAML schema document.
func describeFixture(t *testing.T, document string) map[string]any {
	t.Helper()
	var schema map[string]any
	if err := yaml.Unmarshal([]byte(document), &schema); err != nil {
		t.Fatalf("failed to parse the schema fixture: %v", err)
	}
	return schema
}

// describeJSON returns the node at path as JSON.
func describeJSON(t *testing.T, schema map[string]any, path string) string {
	t.Helper()
	node, err := config.DescribeSchema(schema, path)
	if err != nil {
		t.Fatalf("expected no error for %q, got %v", path, err)
	}
	data, err := json.Marshal(node)
	if err != nil {
		t.Fatalf("failed to marshal the node for %q: %v", path, err)
	}
	return string(data)
}

// declaredPaths maps each path a raw schema declares to the keys under it, stopping at depth 12.
// Free keys show up as "anyname".
func declaredPaths(root map[string]any) map[string][]string {
	var children func(schema map[string]any, seen map[string]bool, out map[string][]map[string]any)
	children = func(schema map[string]any, seen map[string]bool, out map[string][]map[string]any) {
		if ref, ok := schema["$ref"].(string); ok && !seen[ref] {
			seen = maps.Clone(seen)
			seen[ref] = true
			target := root
			for _, segment := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				target = target[segment].(map[string]any)
			}
			children(target, seen, out)
		}
		properties, _ := schema["properties"].(map[string]any)
		for name, raw := range properties {
			if child, ok := raw.(map[string]any); ok {
				out[name] = append(out[name], child)
			}
		}
		if values, ok := schema["additionalProperties"].(map[string]any); ok {
			out["anyname"] = append(out["anyname"], values)
		}
		for _, keyword := range []string{"items", "then", "else"} {
			if branch, ok := schema[keyword].(map[string]any); ok {
				children(branch, seen, out)
			}
		}
		for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
			branches, _ := schema[keyword].([]any)
			for _, raw := range branches {
				if branch, ok := raw.(map[string]any); ok {
					children(branch, seen, out)
				}
			}
		}
	}

	paths := map[string][]string{}
	var walk func(nodes []map[string]any, path string, depth int)
	walk = func(nodes []map[string]any, path string, depth int) {
		out := map[string][]map[string]any{}
		for _, node := range nodes {
			children(node, map[string]bool{}, out)
		}
		paths[path] = slices.Sorted(maps.Keys(out))
		if depth > 12 {
			return
		}
		for name, nodes := range out {
			walk(nodes, strings.TrimPrefix(path+"."+name, "."), depth+1)
		}
	}
	walk([]map[string]any{root}, "", 0)
	return paths
}

// nodeKeys lists the keys under a node, in the same form as declaredPaths.
func nodeKeys(node *config.SchemaNode) []string {
	keys := slices.Collect(maps.Keys(node.Properties))
	if _, ok := node.AdditionalProperties.(*config.SchemaNode); ok {
		keys = append(keys, "anyname")
	}
	if node.Items != nil {
		keys = append(keys, nodeKeys(node.Items)...)
	}
	return keys
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestDescribeSchema covers lookup by path, refs, branches and sensitive defaults.
func TestDescribeSchema(t *testing.T) {
	t.Run("ReturnsOneLevelWithoutPath", func(t *testing.T) {
		// Given a schema with nested keys
		schema := describeFixture(t, describeSchemaFixture)

		// When the root is described
		node, err := config.DescribeSchema(schema, "")

		// Then the top level keys are listed and nothing is below them
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		want := []string{"cluster", "debug", "env", "mirrors", "name", "replicas", "tree", "vault", "zone"}
		if got := slices.Sorted(maps.Keys(node.Properties)); !slices.Equal(got, want) {
			t.Errorf("expected keys %v, got %v", want, got)
		}
		if node.Properties["cluster"].Properties != nil || node.Properties["mirrors"].Items != nil {
			t.Error("expected no keys below the first level")
		}
		if !node.Properties["name"].Required || !node.Properties["debug"].Required || node.Properties["zone"].Required {
			t.Error("expected name and debug to be the required keys")
		}
	})

	t.Run("ResolvesRefAndKeepsSiblingKeys", func(t *testing.T) {
		// Given a key that refers to a definition
		schema := describeFixture(t, describeSchemaFixture)

		// When the key is described
		got := describeJSON(t, schema, "name")

		// Then the node has the fields of the definition and of the key
		want := `{"type":"string","description":"Name of the context.","pattern":"^[a-z]+$","required":true}`
		if got != want {
			t.Errorf("expected %s, got %s", want, got)
		}
	})

	t.Run("KeepsFalsyDefaults", func(t *testing.T) {
		// Given defaults of false and zero
		schema := describeFixture(t, describeSchemaFixture)

		// When the keys are described
		replicas, debug := describeJSON(t, schema, "replicas"), describeJSON(t, schema, "debug")

		// Then both defaults are in the output
		if !strings.Contains(replicas, `"default":0`) || !strings.Contains(debug, `"default":false`) {
			t.Errorf("expected the falsy defaults, got %s and %s", replicas, debug)
		}
	})

	t.Run("ListsAlternativeConstraints", func(t *testing.T) {
		// Given a key that accepts one of two formats
		schema := describeFixture(t, describeSchemaFixture)

		// When the key is described
		got := describeJSON(t, schema, "zone")

		// Then the output has both formats and their common type
		want := `{"type":"string","default":"utc","anyOf":[{"type":"string","enum":["utc","browser"]},{"type":"string","pattern":"^[A-Z]"}]}`
		if got != want {
			t.Errorf("expected %s, got %s", want, got)
		}
	})

	t.Run("AddsConditionalKeysWithoutChangingDeclaredOnes", func(t *testing.T) {
		// Given a then branch that declares a new key and constrains an old one
		schema := describeFixture(t, describeSchemaFixture)

		// When the keys are described
		driver, size := describeJSON(t, schema, "cluster.driver"), describeJSON(t, schema, "cluster.size")

		// Then the new key exists and the old key keeps its type
		if !strings.Contains(driver, `"enum":["talos"]`) {
			t.Errorf("expected the conditional key, got %s", driver)
		}
		if size != `{"type":"integer"}` {
			t.Errorf("expected the declared type, got %s", size)
		}
		if _, err := config.DescribeSchema(schema, "unlisted"); err == nil {
			t.Error("expected the keys of an if test to be absent")
		}
	})

	t.Run("MatchesAnyNameInMapAndSkipsListEntries", func(t *testing.T) {
		// Given a map and a list
		schema := describeFixture(t, describeSchemaFixture)

		// When keys below them are described
		board := describeJSON(t, schema, "cluster.nodes.worker-1.board")
		host := describeJSON(t, schema, "mirrors.host")

		// Then each path resolves
		if board != `{"type":"string","required":true}` {
			t.Errorf("unexpected map value: %s", board)
		}
		if host != `{"type":"string","pattern":"^[a-z]+$"}` {
			t.Errorf("unexpected list entry: %s", host)
		}
	})

	t.Run("StopsAtRecursiveRef", func(t *testing.T) {
		// Given a definition that refers to itself
		schema := describeFixture(t, describeSchemaFixture)

		// When the key is described
		got := describeJSON(t, schema, "tree")

		// Then the walk ends
		if got != `{"type":"object","properties":{"next":{}}}` {
			t.Errorf("unexpected recursive node: %s", got)
		}
	})

	t.Run("OmitsSensitiveDefaults", func(t *testing.T) {
		// Given defaults at sensitive keys, and in the defaults of their parents
		schema := describeFixture(t, describeSchemaFixture)

		// When every declared path is described
		var output strings.Builder
		for path := range declaredPaths(schema) {
			if path != "unlisted" && !strings.HasPrefix(path, "tree.") {
				output.WriteString(describeJSON(t, schema, path))
			}
		}

		// Then no secret is in the output, and the other defaults stay
		if strings.Contains(output.String(), "hunter") {
			t.Errorf("expected no sensitive default, got %s", output.String())
		}
		if !strings.Contains(output.String(), `"board":"pi"`) || !strings.Contains(output.String(), `"size":3`) {
			t.Errorf("expected the other defaults, got %s", output.String())
		}
	})

	t.Run("OmitsSensitiveDefaultsInEveryLayout", func(t *testing.T) {
		// Given schemas that mark a key sensitive away from the place that holds its default
		documents := map[string]string{
			"BranchMarksKey":       `{properties: {k: {type: string, default: LEAK, allOf: [{sensitive: true}]}}}`,
			"ThenMarksKey":         `{properties: {k: {default: LEAK, then: {sensitive: true}}}}`,
			"OuterBranchMarksKey":  `{properties: {c: {default: {tok: LEAK}, properties: {tok: {}}}}, allOf: [{properties: {c: {properties: {tok: {sensitive: true}}}}}]}`,
			"OuterBranchMarksTree": `{properties: {c: {properties: {tok: {default: LEAK}}}}, allOf: [{properties: {c: {sensitive: true}}}]}`,
			"BranchMarksMapValue":  `{properties: {m: {default: {a: {p: LEAK}}, additionalProperties: {properties: {p: {}}}, allOf: [{additionalProperties: {properties: {p: {sensitive: true}}}}]}}}`,
			"BranchMarksListEntry": `{properties: {l: {default: [{p: LEAK}], items: {properties: {p: {}}}, anyOf: [{items: {properties: {p: {sensitive: true}}}}]}}}`,
			"KeysBesideRef":        `{$defs: {cr: {properties: {tok: {sensitive: true}}}}, properties: {c: {$ref: '#/$defs/cr', default: {tok: LEAK}, properties: {user: {type: string}}}}}`,
			"AlternativeDefault":   `{properties: {k: {anyOf: [{type: string, default: LEAK}, {type: string, sensitive: true}]}}}`,
			"SecondPattern":        `{properties: {m: {default: {b1: LEAK}, patternProperties: {'^a': {type: string}, '^b': {type: string, sensitive: true}}}}}`,
			"PatternOnDeclaredKey": `{properties: {o: {default: {tok: LEAK}, properties: {tok: {default: LEAK}}, patternProperties: {'^tok': {sensitive: true}}}}}`,
			"RecursiveRef":         `{$defs: {n: {properties: {s: {sensitive: true}, next: {$ref: '#/$defs/n'}}}}, properties: {c: {$ref: '#/$defs/n', default: {next: {s: LEAK}}}}}`,
		}

		for name, document := range documents {
			schema := describeFixture(t, document)

			// When every declared path is described
			var output strings.Builder
			for path := range declaredPaths(schema) {
				if node, err := config.DescribeSchema(schema, path); err == nil {
					data, _ := json.Marshal(node)
					output.Write(data)
				}
			}
			for _, key := range []string{"k", "c", "m", "l"} {
				if node, err := config.DescribeSchema(schema, key); err == nil {
					data, _ := json.Marshal(node)
					output.Write(data)
				}
			}

			// Then the secret is not in the output
			if strings.Contains(output.String(), "LEAK") {
				t.Errorf("%s: %s", name, output.String())
			}
		}
	})

	t.Run("KeepsTheValuesOfEveryCase", func(t *testing.T) {
		// Given cases that give one key different values
		cases := []string{
			`{oneOf: [{properties: {kind: {const: a}}}, {properties: {kind: {const: b}}}]}`,
			`{then: {properties: {kind: {const: a}}}, else: {properties: {kind: {const: b}}}}`,
			`{allOf: [{if: {}, then: {properties: {kind: {const: a}}}}, {if: {}, then: {properties: {kind: {const: b}}}}]}`,
		}

		for _, document := range cases {
			// When the key is described
			got := describeJSON(t, describeFixture(t, document), "kind")

			// Then both values show
			if got != `{"enum":["a","b"]}` {
				t.Errorf("%s: %s", document, got)
			}
		}
	})

	t.Run("KeepsAnOpenMapOpenWhenABranchHasPatterns", func(t *testing.T) {
		// Given an open map with a pattern in a branch
		schema := describeFixture(t, `{properties: {o: {additionalProperties: {type: string}, allOf: [{patternProperties: {'^a': {type: string}}}]}}}`)

		// When a key outside the pattern is described
		_, err := config.DescribeSchema(schema, "o.zzz")

		// Then the key exists
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("MatchesFreeKeysAgainstPatterns", func(t *testing.T) {
		// Given a closed map with a key pattern
		schema := describeFixture(t, `{properties: {m: {additionalProperties: false, patternProperties: {'^a': {type: string}}}}}`)

		// When a matching key and another key are described
		_, matched := config.DescribeSchema(schema, "m.abc")
		_, other := config.DescribeSchema(schema, "m.zzz")

		// Then only the matching key exists
		if matched != nil || other == nil {
			t.Errorf("expected only m.abc to exist, got %v and %v", matched, other)
		}
	})

	t.Run("MarksKeyRequiredWhenAllOfDeclaresIt", func(t *testing.T) {
		// Given a required key that only an allOf branch declares
		schema := describeFixture(t, `{required: [x], allOf: [{properties: {x: {type: string}}}]}`)

		// When the key is described
		got := describeJSON(t, schema, "x")

		// Then it is required
		if got != `{"type":"string","required":true}` {
			t.Errorf("unexpected node: %s", got)
		}
	})

	t.Run("FailsOnPathWithNoKeys", func(t *testing.T) {
		// Given a path of separators only
		schema := describeFixture(t, describeSchemaFixture)

		// When it is described
		_, err := config.DescribeSchema(schema, ".")

		// Then it fails
		if err == nil {
			t.Error("expected an error")
		}
	})

	t.Run("FailsOnUnknownPath", func(t *testing.T) {
		// Given a path that the schema does not declare
		schema := describeFixture(t, describeSchemaFixture)

		// When it is described
		_, err := config.DescribeSchema(schema, "cluster.nope")

		// Then the error names the path and the hint lists the keys near it
		var typed *werror.WindsorError
		if !errors.As(err, &typed) {
			t.Fatalf("expected a werror, got %v", err)
		}
		if !strings.Contains(typed.Message, `"cluster.nope"`) || !strings.Contains(typed.Remediation, "driver, nodes, size, token") {
			t.Errorf("unexpected error: %q hint %q", typed.Message, typed.Remediation)
		}
	})

	t.Run("ReturnsKeysOfEveryPathOfTheCoreSchema", func(t *testing.T) {
		// Given a copy of the schema of the core blueprint
		data, err := os.ReadFile("testdata/core_schema.yaml")
		if err != nil {
			t.Fatalf("failed to read the schema: %v", err)
		}
		schema := describeFixture(t, string(data))

		// When each declared path is described
		paths := declaredPaths(schema)

		// Then each path returns all of its keys
		for path, want := range paths {
			node, err := config.DescribeSchema(schema, path)
			if err != nil {
				t.Errorf("%q: %v", path, err)
				continue
			}
			got := nodeKeys(node)
			for _, key := range want {
				if !slices.Contains(got, key) {
					t.Errorf("%q: expected key %q, got %v", path, key, got)
				}
			}
		}
		if len(paths) < 500 {
			t.Errorf("expected the full core schema, got %d paths", len(paths))
		}
	})

	t.Run("KeepsTheCoreRootBelow32KiB", func(t *testing.T) {
		// Given a copy of the schema of the core blueprint
		data, err := os.ReadFile("testdata/core_schema.yaml")
		if err != nil {
			t.Fatalf("failed to read the schema: %v", err)
		}
		schema := describeFixture(t, string(data))

		// When the root is described
		root := describeJSON(t, schema, "")

		// Then the output is below the limit
		if len(root) >= 32*1024 {
			t.Errorf("expected less than 32 KiB, got %d bytes", len(root))
		}
	})
}
