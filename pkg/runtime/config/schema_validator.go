// SchemaValidator checks context values against a JSON Schema (draft 2020-12), and reads defaults
// and sensitive paths out of it. Fragments deep-merge into one map that's compiled lazily on the
// next Validate. Loading another fragment drops the compiled schema and the sensitive path cache.

package config

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/kaptinlin/jsonschema"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// SchemaValidator holds the merged schema and what has been derived from it.
type SchemaValidator struct {
	shell    shell.Shell
	Shims    *Shims
	Schema   map[string]any
	compiled *jsonschema.Schema

	// sensitivePaths caches the GetSensitivePaths walk. sensitivePathsOK tells an empty result
	// apart from one that hasn't been computed.
	sensitivePaths   []string
	sensitivePathsOK bool

	// lastReportedErrors fingerprints the last error set shown to the user, so a second validation
	// of the same bad data doesn't print it again.
	lastReportedErrors string
}

// SchemaValidationResult is the outcome of Validate. Defaults are the schema defaults, whatever
// the validated values were.
type SchemaValidationResult struct {
	Valid    bool           `json:"valid"`
	Errors   []string       `json:"errors,omitempty"`
	Defaults map[string]any `json:"defaults,omitempty"`
}

// =============================================================================
// Constructor
// =============================================================================

// NewSchemaValidator returns a validator with no schema loaded. It panics on a nil shell.
func NewSchemaValidator(shell shell.Shell) *SchemaValidator {
	if shell == nil {
		panic("shell is required")
	}

	return &SchemaValidator{
		shell: shell,
		Shims: NewShims(),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// LoadSchema reads a schema fragment from disk and merges it like LoadSchemaFromBytes.
func (sv *SchemaValidator) LoadSchema(schemaPath string) error {
	schemaContent, err := sv.Shims.ReadFile(schemaPath)
	if err != nil {
		return werror.Wrap(err, "failed to read schema file %s", schemaPath)
	}

	return sv.LoadSchemaFromBytes(schemaContent)
}

// LoadSchemaFromBytes merges a YAML schema fragment into the loaded schema, later fragments
// generally winning. Each fragment needs the draft 2020-12 $schema URI. A schema that will not
// compile only fails at the next Validate.
func (sv *SchemaValidator) LoadSchemaFromBytes(schemaContent []byte) error {
	var newSchema map[string]any
	if err := yaml.Unmarshal(schemaContent, &newSchema); err != nil {
		return werror.Wrap(err, "failed to parse schema YAML")
	}

	if err := sv.validateSchemaStructure(newSchema); err != nil {
		return werror.Wrap(err, "invalid schema structure")
	}

	if sv.Schema == nil {
		sv.Schema = newSchema
	} else {
		sv.Schema = sv.mergeSchema(sv.Schema, newSchema)
	}
	sv.compiled = nil
	sv.sensitivePaths = nil
	sv.sensitivePathsOK = false
	return nil
}

// Validate checks values and returns one "<path>: <keyword>: <message>" line per violation, plus
// the schema defaults. Sensitive values are redacted from the lines, since the library quotes the
// values it rejects.
func (sv *SchemaValidator) Validate(values map[string]any) (*SchemaValidationResult, error) {
	schema, err := sv.ensureCompiled()
	if err != nil {
		return nil, err
	}

	evaluation := schema.ValidateMap(values)
	result := &SchemaValidationResult{
		Valid:    evaluation.IsValid(),
		Errors:   collectErrors(evaluation, NewSensitiveRedactor(sv.GetSensitivePaths(), values)),
		Defaults: extractDefaults(sv.Schema),
	}
	return result, nil
}

// MarkErrorsReported records errs as already shown to the user, replacing any earlier set.
func (sv *SchemaValidator) MarkErrorsReported(errs []string) {
	sv.lastReportedErrors = errorSetFingerprint(errs)
}

// ErrorsAlreadyReported reports whether errs is the set last passed to MarkErrorsReported, in any
// order.
func (sv *SchemaValidator) ErrorsAlreadyReported(errs []string) bool {
	return sv.lastReportedErrors != "" && sv.lastReportedErrors == errorSetFingerprint(errs)
}

// errorSetFingerprint ignores order, because collectErrors follows map iteration and the same bad
// data can list its errors differently each time.
func errorSetFingerprint(errs []string) string {
	sorted := make([]string, len(errs))
	copy(sorted, errs)
	sort.Strings(sorted)
	return strings.Join(sorted, "\x00")
}

// FormatValidationErrors renders errors as an indented list, one per line, starting with a
// newline.
func FormatValidationErrors(errs []string) string {
	var b strings.Builder
	for _, e := range errs {
		b.WriteString("\n  - ")
		b.WriteString(e)
	}
	return b.String()
}

// GetSchemaDefaults returns the schema's declared defaults as a nested map. It reads the raw
// merged schema, so it works without compiling. It errors if no schema is loaded.
func (sv *SchemaValidator) GetSchemaDefaults() (map[string]any, error) {
	if sv.Schema == nil {
		return nil, fmt.Errorf("config schema has not been loaded")
	}
	return extractDefaults(sv.Schema), nil
}

// GetSensitivePaths returns the sorted dotted paths marked `sensitive: true`, with "*" for a
// dynamic key or list item. It returns nil with no schema. The slice is cached and shared, so
// don't modify it.
func (sv *SchemaValidator) GetSensitivePaths() []string {
	if sv.Schema == nil {
		return nil
	}
	if sv.sensitivePathsOK {
		return sv.sensitivePaths
	}

	var paths []string
	collectSensitivePaths(sv.Schema, "", &paths)
	sort.Strings(paths)

	deduped := paths[:0]
	for i, path := range paths {
		if i == 0 || path != paths[i-1] {
			deduped = append(deduped, path)
		}
	}

	sv.sensitivePaths = deduped
	sv.sensitivePathsOK = true
	return sv.sensitivePaths
}

// =============================================================================
// Private Methods
// =============================================================================

// ensureCompiled compiles the merged schema on first use and caches it until the next fragment
// loads.
func (sv *SchemaValidator) ensureCompiled() (*jsonschema.Schema, error) {
	if sv.Schema == nil {
		return nil, fmt.Errorf("config schema has not been loaded")
	}
	if sv.compiled != nil {
		return sv.compiled, nil
	}

	schemaJSON, err := json.Marshal(sv.Schema)
	if err != nil {
		return nil, werror.Wrap(err, "failed to marshal merged schema to JSON")
	}

	compiled, err := jsonschema.NewCompiler().Compile(schemaJSON)
	if err != nil {
		return nil, werror.Wrap(err, "failed to compile schema")
	}
	sv.compiled = compiled
	return compiled, nil
}

// validateSchemaStructure requires the draft 2020-12 $schema URI, and gives the retired windsorcli
// dialect its own migration hint. A $schema that is not a string gets through.
func (sv *SchemaValidator) validateSchemaStructure(schema map[string]any) error {
	const (
		canonicalSchemaURI = "https://json-schema.org/draft/2020-12/schema"
		legacyWindsorURI   = "https://windsorcli.dev/draft/2026-02/schema"
	)

	schemaVersion, ok := schema["$schema"]
	if !ok {
		return werror.New("The schema has no '$schema' field.", fmt.Sprintf("Add '$schema: %s' to the schema.", canonicalSchemaURI), nil)
	}

	if schemaStr, ok := schemaVersion.(string); ok {
		if schemaStr == legacyWindsorURI {
			return werror.New(fmt.Sprintf("The schema uses the '%s' dialect, which windsor v0.9.0 removed.", legacyWindsorURI),
				fmt.Sprintf("Replace '$schema' with '%s'.", canonicalSchemaURI), nil)
		}
		if schemaStr != canonicalSchemaURI {
			return werror.New(fmt.Sprintf("The schema version %s is not supported.", schemaStr),
				fmt.Sprintf("Set '$schema' to '%s'.", canonicalSchemaURI), nil)
		}
	}

	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// extractDefaults follows only properties, and only into type: object. Nested defaults replace the
// object's own default. The library's defaults won't create missing parents, hence this walk.
func extractDefaults(schema map[string]any) map[string]any {
	defaults := map[string]any{}

	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return defaults
	}

	for propName, propSchema := range properties {
		propSchemaMap, ok := propSchema.(map[string]any)
		if !ok {
			continue
		}
		if defaultValue, hasDefault := propSchemaMap["default"]; hasDefault {
			defaults[propName] = defaultValue
		}
		if propType, _ := propSchemaMap["type"].(string); propType == "object" {
			nested := extractDefaults(propSchemaMap)
			if len(nested) > 0 {
				defaults[propName] = nested
			}
		}
	}
	return defaults
}

// collectSensitivePaths appends each sensitive path under prefix, following properties,
// additionalProperties, items, patternProperties, allOf, anyOf and oneOf. It does not resolve
// $ref, and may append duplicates.
func collectSensitivePaths(schema map[string]any, prefix string, out *[]string) {
	joinPath := func(segment string) string {
		if prefix == "" {
			return segment
		}
		return prefix + "." + segment
	}

	if properties, ok := schema["properties"].(map[string]any); ok {
		for propName, propSchema := range properties {
			propSchemaMap, ok := propSchema.(map[string]any)
			if !ok {
				continue
			}
			path := joinPath(propName)
			if propSchemaMap["sensitive"] == true {
				*out = append(*out, path)
			}
			collectSensitivePaths(propSchemaMap, path, out)
		}
	}

	for _, mapKeyword := range []string{"additionalProperties", "items", "patternProperties"} {
		region, ok := schema[mapKeyword].(map[string]any)
		if !ok {
			continue
		}
		path := joinPath("*")
		if mapKeyword != "patternProperties" {
			if region["sensitive"] == true {
				*out = append(*out, path)
			}
			collectSensitivePaths(region, path, out)
			continue
		}
		for _, patternSchema := range region {
			patternSchemaMap, ok := patternSchema.(map[string]any)
			if !ok {
				continue
			}
			if patternSchemaMap["sensitive"] == true {
				*out = append(*out, path)
			}
			collectSensitivePaths(patternSchemaMap, path, out)
		}
	}

	for _, composition := range []string{"allOf", "anyOf", "oneOf"} {
		branches, ok := schema[composition].([]any)
		if !ok {
			continue
		}
		for _, branch := range branches {
			if branchMap, ok := branch.(map[string]any); ok {
				collectSensitivePaths(branchMap, prefix, out)
			}
		}
	}
}
