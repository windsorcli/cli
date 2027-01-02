// The state location is the part of a backend config that says where a state lives, such as an s3
// bucket and key. terraform init -reconfigure copies no state, so running it after a location change
// strands the existing state and the next apply creates every resource again. Anything that adds
// -reconfigure has to check BackendLocationChanged first.

package terraform

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// =============================================================================
// Constants
// =============================================================================

// backendLocationFields lists the fields that name where a state lives, for each backend type. Any
// other field only says how to reach the same state.
var backendLocationFields = map[string]map[string]bool{
	"kubernetes": {"namespace": true, "secret_suffix": true},
	"s3":         {"bucket": true, "key": true, "region": true, "endpoint": true, "endpoints": true, "workspace_key_prefix": true},
	"azurerm":    {"storage_account_name": true, "container_name": true, "key": true, "resource_group_name": true, "subscription_id": true, "environment": true, "endpoint": true},
	"gcs":        {"bucket": true, "prefix": true, "storage_custom_endpoint": true},
	"local":      {"path": true, "workspace_dir": true},
}

// =============================================================================
// Public Methods
// =============================================================================

// BackendLocationFields returns the fields that name where a state lives for a backend type. The bool
// is false for a type with no known fields.
func BackendLocationFields(backendType string) (map[string]bool, bool) {
	fields, known := backendLocationFields[backendType]
	return fields, known
}

// BackendLocationChanged reports whether initArgs put the state somewhere other than the backend
// pointer in dataDir does. A field that only one side sets counts as a change, and so does a
// backend-config file that can't be read. It's false with no pointer or a pointer of another type.
func BackendLocationChanged(readFile func(string) ([]byte, error), dataDir, backendType string, initArgs []string) bool {
	fields, known := backendLocationFields[backendType]
	if !known || dataDir == "" {
		return false
	}
	data, err := readFile(filepath.Join(dataDir, "terraform.tfstate"))
	if err != nil {
		return false
	}
	var pointer struct {
		Backend struct {
			Type   string         `json:"type"`
			Config map[string]any `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(data, &pointer); err != nil || pointer.Backend.Type != backendType {
		return false
	}
	configured, ok := backendLocationValues(readFile, fields, initArgs)
	if !ok {
		return true
	}
	for field := range fields {
		current := locationValue(backendType, field, pointer.Backend.Config[field])
		if !reflect.DeepEqual(current, locationValue(backendType, field, configured[field])) {
			return true
		}
	}
	return false
}

// =============================================================================
// Helpers
// =============================================================================

// backendLocationValues returns the values that initArgs set for the location fields, with the ones
// from any backend-config file. The last arg wins, as it does in terraform. The bool is false when a
// file or a value can't be read. Blocks in a file are ignored, because no location field is a block.
func backendLocationValues(readFile func(string) ([]byte, error), fields map[string]bool, initArgs []string) (map[string]any, bool) {
	values := map[string]any{}
	for _, arg := range initArgs {
		setting, isBackendConfig := strings.CutPrefix(arg, "-backend-config=")
		if !isBackendConfig {
			continue
		}
		if field, value, hasValue := strings.Cut(setting, "="); hasValue {
			if !fields[field] {
				continue
			}
			values[field] = value
			if field != "endpoints" || value == "" {
				continue
			}
			expr, diags := hclsyntax.ParseExpression([]byte(value), field, hcl.InitialPos)
			if diags.HasErrors() {
				return nil, false
			}
			decoded, ok := literalValue(expr)
			if !ok {
				return nil, false
			}
			values[field] = decoded
			continue
		}
		content, err := readFile(setting)
		if err != nil {
			return nil, false
		}
		parsed, diags := hclsyntax.ParseConfig(content, setting, hcl.InitialPos)
		if diags.HasErrors() {
			return nil, false
		}
		body, ok := parsed.Body.(*hclsyntax.Body)
		if !ok {
			return nil, false
		}
		for field, attribute := range body.Attributes {
			if !fields[field] {
				continue
			}
			decoded, ok := literalValue(attribute.Expr)
			if !ok {
				return nil, false
			}
			values[field] = decoded
		}
	}
	return values, true
}

// literalValue returns an HCL expression as the value its JSON form decodes to, so it compares with
// a backend pointer. The bool is false for an expression that needs variables or functions.
func literalValue(expr hcl.Expression) (any, bool) {
	value, diags := expr.Value(nil)
	if diags.HasErrors() {
		return nil, false
	}
	encoded, err := ctyjson.Marshal(value, value.Type())
	if err != nil {
		return nil, false
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil, false
	}
	return decoded, true
}

// locationValue returns value in the form BackendLocationChanged compares. Terraform records an unset
// field as null, so null, an empty string, and a map of nulls are all nil. An unset kubernetes
// namespace is "default", which is the namespace terraform uses then.
func locationValue(backendType, field string, value any) any {
	if nested, ok := value.(map[string]any); ok {
		set := map[string]any{}
		for key, item := range nested {
			if item != nil && item != "" {
				set[key] = item
			}
		}
		if len(set) > 0 {
			return set
		}
		value = nil
	}
	if value == "" {
		value = nil
	}
	if value == nil && backendType == "kubernetes" && field == "namespace" {
		return "default"
	}
	return value
}
