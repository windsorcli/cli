package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
	"github.com/windsorcli/cli/internal/werror"
)

// Loading and saving contexts/<context>/values.yaml. An existing file is patched at the changed
// paths so that comments and key order survive; a new file is written in header order.

// =============================================================================
// Types
// =============================================================================

// valuesSource reads and writes values.yaml.
type valuesSource struct {
	shims           *Shims
	schemaValidator *SchemaValidator
	policy          *persistencePolicy
}

// =============================================================================
// Constructor
// =============================================================================

// newValuesSource returns a valuesSource. A nil schemaValidator skips validation.
func newValuesSource(shims *Shims, schemaValidator *SchemaValidator, policy *persistencePolicy) *valuesSource {
	if shims == nil {
		shims = NewShims()
	}
	if policy == nil {
		policy = newPersistencePolicy()
	}

	return &valuesSource{
		shims:           shims,
		schemaValidator: schemaValidator,
		policy:          policy,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Load reads the context's values.yaml. Schema failures only print a warning and the values are
// still returned. A file that can't be statted counts as missing.
func (s *valuesSource) Load(basePath, contextName string) (map[string]any, bool, error) {
	valuesPath := filepath.Join(basePath, "contexts", contextName, "values.yaml")
	if _, err := s.shims.Stat(valuesPath); err != nil {
		return nil, false, nil
	}

	fileData, err := s.shims.ReadFile(valuesPath)
	if err != nil {
		return nil, false, werror.Wrap(err, "error reading values.yaml")
	}

	var values map[string]any
	if err := s.shims.YamlUnmarshal(fileData, &values); err != nil {
		return nil, false, werror.Wrap(err, "error unmarshalling values.yaml")
	}

	if s.schemaValidator != nil && s.schemaValidator.Schema != nil {
		if result, err := s.schemaValidator.Validate(values); err == nil && !result.Valid {
			fmt.Fprintf(os.Stderr, "Warning: values.yaml validation failed (config still loaded):%s\n", FormatValidationErrors(result.Errors))
			s.schemaValidator.MarkErrorsReported(result.Errors)
		}
	}

	return values, true, nil
}

// Save writes values.yaml in full if it's missing. An existing one is only touched when overwrite
// is true, and then just at overrides and deletes. wrote is false when nothing was written, so the
// caller knows its changes are still pending.
func (s *valuesSource) Save(
	basePath string,
	contextName string,
	data map[string]any,
	overrides map[string]any,
	deletes []string,
	overwrite bool,
	input persistencePolicyInput,
) (wrote bool, err error) {
	contextDir := filepath.Join(basePath, "contexts", contextName)
	if err := s.shims.MkdirAll(contextDir, 0755); err != nil {
		return false, werror.Wrap(err, "error creating context directory")
	}

	if len(data) == 0 {
		return false, nil
	}

	valuesPath := filepath.Join(contextDir, "values.yaml")
	valuesExists := false
	if _, err := s.shims.Stat(valuesPath); err == nil {
		valuesExists = true
	}

	if valuesExists && !overwrite {
		return false, nil
	}

	partition := s.policy.Partition(data, input)

	if valuesExists {
		return s.patchValues(valuesPath, overrides, deletes, partition.Values, input)
	}

	marshaled, err := s.shims.YamlMarshal(orderedValues(partition.Values, headerOrder()))
	if err != nil {
		return false, werror.Wrap(err, "error marshalling values.yaml")
	}

	if err := s.shims.WriteFile(valuesPath, marshaled, 0644); err != nil {
		return false, werror.Wrap(err, "error writing values.yaml")
	}

	return true, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// patchValues applies overrides and deletes to the file. If the file can't be parsed it's
// overwritten with fullValues, losing its comments and whatever couldn't be read.
func (s *valuesSource) patchValues(valuesPath string, overrides map[string]any, deletes []string, fullValues map[string]any, input persistencePolicyInput) (bool, error) {
	overridesPartition := s.policy.Partition(overrides, input)
	if len(overridesPartition.Values) == 0 && len(deletes) == 0 {
		return false, nil
	}

	merged, patchable := s.mergedValuesYAML(valuesPath, overridesPartition.Values, deletes)
	if !patchable {
		if len(fullValues) == 0 {
			return false, nil
		}
		var err error
		merged, err = s.shims.YamlMarshal(orderedValues(fullValues, headerOrder()))
		if err != nil {
			return false, werror.Wrap(err, "error marshalling values.yaml")
		}
	}

	if err := s.shims.WriteFile(valuesPath, merged, 0644); err != nil {
		return false, werror.Wrap(err, "error writing values.yaml")
	}

	return true, nil
}

// mergedValuesYAML returns the file with overrides and deletes applied, or false if the file or the
// overrides don't parse as a YAML mapping.
func (s *valuesSource) mergedValuesYAML(valuesPath string, overrideValues map[string]any, deletes []string) ([]byte, bool) {
	current, err := s.shims.ReadFile(valuesPath)
	if err != nil {
		return nil, false
	}

	dstMap, ok := parseRootMapping(current)
	if !ok {
		return nil, false
	}

	if len(overrideValues) > 0 {
		srcBytes, err := s.shims.YamlMarshal(overrideValues)
		if err != nil {
			return nil, false
		}
		srcMap, ok := parseRootMapping(srcBytes)
		if !ok {
			return nil, false
		}
		mergeMappingNodes(dstMap, srcMap)
	}

	removeMappingKeys(dstMap, deletes)

	rendered := dstMap.String()
	if !strings.HasSuffix(rendered, "\n") {
		rendered += "\n"
	}
	return []byte(rendered), true
}

// parseRootMapping returns the root mapping of the first YAML document, keeping comments.
func parseRootMapping(source []byte) (*ast.MappingNode, bool) {
	file, err := parser.ParseBytes(source, parser.ParseComments)
	if err != nil || len(file.Docs) == 0 || file.Docs[0].Body == nil {
		return nil, false
	}
	m, ok := file.Docs[0].Body.(*ast.MappingNode)
	return m, ok
}

// mergeMappingNodes merges src into dst in place, recursing where both sides are mappings. Keys
// only in dst stay.
func mergeMappingNodes(dst, src *ast.MappingNode) {
	byKey := make(map[string]*ast.MappingValueNode, len(dst.Values))
	for _, v := range dst.Values {
		byKey[v.Key.String()] = v
	}

	for _, srcVal := range src.Values {
		dstVal, exists := byKey[srcVal.Key.String()]
		if !exists {
			dst.Values = append(dst.Values, srcVal)
			continue
		}

		dstChild, dstIsMap := dstVal.Value.(*ast.MappingNode)
		srcChild, srcIsMap := srcVal.Value.(*ast.MappingNode)
		if dstIsMap && srcIsMap {
			mergeMappingNodes(dstChild, srcChild)
			continue
		}
		dstVal.Value = srcVal.Value
	}
}

// removeMappingKeys drops the named top-level keys from m.
func removeMappingKeys(m *ast.MappingNode, keys []string) {
	if len(keys) == 0 {
		return
	}

	remove := make(map[string]bool, len(keys))
	for _, key := range keys {
		remove[key] = true
	}

	kept := m.Values[:0]
	for _, v := range m.Values {
		if !remove[v.Key.String()] {
			kept = append(kept, v)
		}
	}
	m.Values = kept
}
