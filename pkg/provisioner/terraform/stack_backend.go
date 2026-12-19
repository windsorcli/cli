// The backend functions of the TerraformStack handle a change of the kubernetes backend namespace
// or secret suffix and the turn-on of terraform.backend.auto_prefix.
// A write operation moves the state of a component with terraform init -migrate-state.
// A plan reads the state from the namespace in the backend pointer and writes nothing to the cluster.

package terraform

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	envvars "github.com/windsorcli/cli/pkg/runtime/env"
)

// =============================================================================
// Types
// =============================================================================

// KubernetesLocation is the namespace and the secret suffix of a kubernetes backend state.
type KubernetesLocation struct {
	Namespace    string
	SecretSuffix string
}

// =============================================================================
// Public Methods
// =============================================================================

// String returns the namespace and the secret suffix of the location.
func (l KubernetesLocation) String() string {
	return fmt.Sprintf("namespace %s, secret suffix %s", l.Namespace, l.SecretSuffix)
}

// KubernetesNamespaceChange returns the namespace in the backend pointer of the component when it
// differs from the configured kubernetes backend namespace, as kubernetesNamespaceChange describes.
// It reads files only and runs no terraform command. It does not need the component directory.
func (s *TerraformStack) KubernetesNamespaceChange(componentID string) (string, bool, error) {
	terraformArgs, err := s.runtime.TerraformProvider.GenerateTerraformArgs(componentID, false)
	if err != nil {
		return "", false, werror.Wrap(err, "error generating terraform args for %s", componentID)
	}
	previous, changed := s.kubernetesNamespaceChange(map[string]string{"TF_DATA_DIR": terraformArgs.TFDataDir}, terraformArgs)
	return previous, changed, nil
}

// KubernetesLocationChange returns the location in the backend pointer of the component when it
// differs from the configured kubernetes backend location, as kubernetesLocationChange describes.
// It reads files only and runs no terraform command.
func (s *TerraformStack) KubernetesLocationChange(componentID string) (KubernetesLocation, bool, error) {
	terraformArgs, err := s.runtime.TerraformProvider.GenerateTerraformArgs(componentID, false)
	if err != nil {
		return KubernetesLocation{}, false, werror.Wrap(err, "error generating terraform args for %s", componentID)
	}
	previous, changed := s.kubernetesLocationChange(map[string]string{"TF_DATA_DIR": terraformArgs.TFDataDir}, terraformArgs)
	return previous, changed, nil
}

// ConfiguredStateSnapshot reads the state of the component at the configured backend location. It
// runs terraform init -reconfigure, so it moves no state, then terraform state pull. It returns nil
// when the location holds no state. It puts the backend pointer back, as keepBackendPointer describes.
func (s *TerraformStack) ConfiguredStateSnapshot(blueprint *blueprintv1alpha1.Blueprint, componentID string) (*StateSnapshot, error) {
	return s.reconfiguredStateSnapshot(blueprint, componentID, nil)
}

// KubernetesStateSnapshot reads the state of the component at location, as ConfiguredStateSnapshot
// reads the configured location.
func (s *TerraformStack) KubernetesStateSnapshot(blueprint *blueprintv1alpha1.Blueprint, componentID string, location KubernetesLocation) (*StateSnapshot, error) {
	return s.reconfiguredStateSnapshot(blueprint, componentID, &location)
}

// ReconfigureBackend points the backend pointer of the component at the configured backend location
// with terraform init -reconfigure. It moves no state. It removes the cached inits of the component.
func (s *TerraformStack) ReconfigureBackend(blueprint *blueprintv1alpha1.Blueprint, componentID string) error {
	component, terraformVars, scopedKeys, terraformArgs, cleanup, err := s.prepareComponentOp(blueprint, componentID)
	if err != nil {
		return err
	}
	defer cleanup()
	defer s.forgetInits(componentID)
	return s.runReconfigureInit(component, terraformVars, scopedKeys, terraformArgs.InitArgs)
}

// =============================================================================
// Private Methods
// =============================================================================

// kubernetesNamespaceChange returns the namespace in the backend pointer of a component when it
// differs from the configured kubernetes backend namespace. The bool is false when the backend is
// not kubernetes, the config sets no namespace, the pointer is missing or names another backend
// type, or the namespaces match.
// A pointer with no namespace means "default", because terraform uses that namespace then.
func (s *TerraformStack) kubernetesNamespaceChange(terraformVars map[string]string, terraformArgs *envvars.TerraformArgs) (string, bool) {
	if terraformArgs == nil || terraformArgs.KubernetesNamespace == "" {
		return "", false
	}
	previous, _, ok := s.kubernetesPointerLocation(terraformVars)
	if !ok || previous == terraformArgs.KubernetesNamespace {
		return "", false
	}
	return previous, true
}

// autoPrefixKeyChange returns the legacy key value when the backend pointer of a component holds the
// legacy key and the configured key adds the auto-prefix segment. The bool is false when the option is
// off, the pointer is missing, the backend type differs, or the pointer holds any other key.
// A key that differs for any other reason is left to terraform, which refuses it.
func (s *TerraformStack) autoPrefixKeyChange(terraformVars map[string]string, terraformArgs *envvars.TerraformArgs) (string, bool) {
	if terraformArgs == nil || terraformArgs.LegacyKeyField == "" {
		return "", false
	}
	pointerPath := s.backendPointerPath(terraformVars)
	if pointerPath == "" {
		return "", false
	}
	data, err := s.shims.ReadFile(pointerPath)
	if err != nil {
		return "", false
	}
	var pointer struct {
		Backend struct {
			Type   string         `json:"type"`
			Config map[string]any `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(data, &pointer); err != nil || pointer.Backend.Type != s.runtime.ConfigHandler.GetTerraformBackendType() {
		return "", false
	}
	current, _ := pointer.Backend.Config[terraformArgs.LegacyKeyField].(string)
	if current != terraformArgs.LegacyKeyValue {
		return "", false
	}
	if value, ok := backendArgValue(terraformArgs.InitArgs, terraformArgs.LegacyKeyField); ok && value != current {
		return current, true
	}
	return "", false
}

// kubernetesLocationChange returns the namespace and secret suffix in the backend pointer of a
// component when either differs from the configured kubernetes backend location. The bool is false
// when the configured backend or the pointer is not kubernetes, or the locations match. It compares
// the namespace only when the config or the init args set one. It compares the suffix only when the
// init args set one. A pointer with no namespace means "default".
func (s *TerraformStack) kubernetesLocationChange(terraformVars map[string]string, terraformArgs *envvars.TerraformArgs) (KubernetesLocation, bool) {
	if terraformArgs == nil || s.runtime.ConfigHandler.GetTerraformBackendType() != "kubernetes" {
		return KubernetesLocation{}, false
	}
	namespace, suffix, ok := s.kubernetesPointerLocation(terraformVars)
	if !ok {
		return KubernetesLocation{}, false
	}
	configuredNamespace := terraformArgs.KubernetesNamespace
	if configuredNamespace == "" {
		configuredNamespace, _ = backendArgValue(terraformArgs.InitArgs, "namespace")
	}
	configuredSuffix, hasSuffix := backendArgValue(terraformArgs.InitArgs, "secret_suffix")
	namespaceChanged := configuredNamespace != "" && namespace != configuredNamespace
	suffixChanged := hasSuffix && suffix != configuredSuffix
	if !namespaceChanged && !suffixChanged {
		return KubernetesLocation{}, false
	}
	return KubernetesLocation{Namespace: namespace, SecretSuffix: suffix}, true
}

// kubernetesPointerLocation returns the namespace and secret suffix in the backend pointer of a
// component. The bool is false when the pointer is missing, does not parse, or is not kubernetes.
// A pointer with no namespace returns "default".
func (s *TerraformStack) kubernetesPointerLocation(terraformVars map[string]string) (string, string, bool) {
	pointerPath := s.backendPointerPath(terraformVars)
	if pointerPath == "" {
		return "", "", false
	}
	data, err := s.shims.ReadFile(pointerPath)
	if err != nil {
		return "", "", false
	}
	var pointer struct {
		Backend struct {
			Type   string `json:"type"`
			Config struct {
				Namespace    *string `json:"namespace"`
				SecretSuffix *string `json:"secret_suffix"`
			} `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(data, &pointer); err != nil || pointer.Backend.Type != "kubernetes" {
		return "", "", false
	}
	namespace := "default"
	if pointer.Backend.Config.Namespace != nil && *pointer.Backend.Config.Namespace != "" {
		namespace = *pointer.Backend.Config.Namespace
	}
	suffix := ""
	if pointer.Backend.Config.SecretSuffix != nil {
		suffix = *pointer.Backend.Config.SecretSuffix
	}
	return namespace, suffix, true
}

// backendConfigDrift reports whether the backend pointer of a component differs from the generated
// backend-config args in a field that is not part of the state location. The bool is false when the
// pointer is missing, does not parse, names another backend type than the configured one, or the
// configured type has no entry in locationBackendFields.
// It compares each top-level field that the args set once with a scalar value. It ignores the
// location fields of the backend type, the legacy key field, and any field the args do not set. A null or missing pointer
// field differs from a set arg. A relative path in the args equals the absolute form of the path in
// the pointer, because terraform resolves a relative path from the component directory.
func (s *TerraformStack) backendConfigDrift(terraformVars map[string]string, terraformArgs *envvars.TerraformArgs, componentDir string) bool {
	if terraformArgs == nil {
		return false
	}
	pointerPath := s.backendPointerPath(terraformVars)
	if pointerPath == "" {
		return false
	}
	data, err := s.shims.ReadFile(pointerPath)
	if err != nil {
		return false
	}
	var pointer struct {
		Backend struct {
			Type   string         `json:"type"`
			Config map[string]any `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(data, &pointer); err != nil || pointer.Backend.Type == "" || pointer.Backend.Type != s.runtime.ConfigHandler.GetTerraformBackendType() {
		return false
	}
	locationFields, known := locationBackendFields[pointer.Backend.Type]
	if !known {
		return false
	}
	counts := map[string]int{}
	values := map[string]string{}
	for _, arg := range terraformArgs.InitArgs {
		setting, isBackendConfig := strings.CutPrefix(arg, "-backend-config=")
		field, value, hasValue := strings.Cut(setting, "=")
		if !isBackendConfig || !hasValue || strings.Contains(field, ".") {
			continue
		}
		counts[field]++
		values[field] = value
	}
	for field, value := range values {
		if counts[field] != 1 || locationFields[field] || field == terraformArgs.LegacyKeyField {
			continue
		}
		switch current := pointer.Backend.Config[field].(type) {
		case nil:
			return true
		case string:
			if !sameBackendValue(current, value, componentDir) {
				return true
			}
		case bool:
			if strconv.FormatBool(current) != value {
				return true
			}
		case float64:
			if strconv.FormatFloat(current, 'f', -1, 64) != value {
				return true
			}
		}
	}
	return false
}

// reconfiguredStateSnapshot reads the state of the component with terraform init -reconfigure and
// terraform state pull. With a location, the init uses its namespace and secret suffix instead of the
// configured ones. It does not use initComponent, so it moves no state. It puts the backend pointer
// back, as keepBackendPointer describes.
func (s *TerraformStack) reconfiguredStateSnapshot(blueprint *blueprintv1alpha1.Blueprint, componentID string, location *KubernetesLocation) (*StateSnapshot, error) {
	component, terraformVars, scopedKeys, terraformArgs, cleanup, err := s.prepareComponentOp(blueprint, componentID)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	backendArgs := terraformArgs.InitArgs
	if location != nil {
		backendArgs = withBackendArg(withBackendArg(backendArgs, "namespace", location.Namespace), "secret_suffix", location.SecretSuffix)
	}
	defer s.keepBackendPointer(componentID, terraformVars)()
	if err := s.runReconfigureInit(component, terraformVars, scopedKeys, backendArgs); err != nil {
		return nil, err
	}
	return s.pullStateSnapshot(component, terraformVars, scopedKeys)
}

// runReconfigureInit runs terraform init -reconfigure for a component with backendArgs.
func (s *TerraformStack) runReconfigureInit(component *blueprintv1alpha1.TerraformComponent, terraformVars map[string]string, scopedKeys []string, backendArgs []string) error {
	return s.execTerraformInit(presenter.Background(), component, terraformVars, scopedKeys, append([]string{"-reconfigure"}, defaultInitFlags...), backendArgs)
}

// =============================================================================
// Helpers
// =============================================================================

// locationBackendFields lists, for each backend type, the fields that name where a state lives. A
// change of one of them needs a state move, so backendConfigDrift leaves it to the namespace and
// key handling or to terraform, which refuses it. Any other field only tells terraform how to reach
// the same state, so a change of it needs -reconfigure and no state copy. A backend type that is not
// in the list gets no drift check.
var locationBackendFields = map[string]map[string]bool{
	"kubernetes": {"namespace": true, "secret_suffix": true},
	"s3":         {"bucket": true, "key": true, "region": true, "endpoint": true, "workspace_key_prefix": true},
	"azurerm":    {"storage_account_name": true, "container_name": true, "key": true, "resource_group_name": true, "subscription_id": true, "environment": true, "endpoint": true},
	"gcs":        {"bucket": true, "prefix": true, "storage_custom_endpoint": true},
	"local":      {"path": true, "workspace_dir": true},
}

// sameBackendValue reports whether a backend-config value from the pointer equals one from the args.
// Equal strings match. Two paths also match when they resolve to the same absolute path from dir.
func sameBackendValue(pointerValue, argValue, dir string) bool {
	if pointerValue == argValue {
		return true
	}
	if strings.HasPrefix(pointerValue, "~") || strings.HasPrefix(argValue, "~") {
		return false
	}
	resolve := func(value string) string {
		value = filepath.ToSlash(value)
		if filepath.IsAbs(value) || path.IsAbs(value) {
			return path.Clean(value)
		}
		return path.Join(filepath.ToSlash(dir), value)
	}
	return resolve(pointerValue) == resolve(argValue)
}

// withBackendArg returns a copy of initArgs with the backend-config argument field set to value.
func withBackendArg(initArgs []string, field, value string) []string {
	argPrefix := "-backend-config=" + field + "="
	out := slices.DeleteFunc(slices.Clone(initArgs), func(arg string) bool {
		return strings.HasPrefix(arg, argPrefix)
	})
	return append(out, argPrefix+value)
}

// withBackendNamespace returns a copy of initArgs with the namespace backend-config argument set to namespace.
func withBackendNamespace(initArgs []string, namespace string) []string {
	out := slices.DeleteFunc(slices.Clone(initArgs), func(arg string) bool {
		return strings.HasPrefix(arg, "-backend-config=namespace=")
	})
	return append(out, "-backend-config=namespace="+namespace)
}

// backendArgValue returns the value of the backend-config argument field in initArgs. The bool is
// false when initArgs does not set the field.
func backendArgValue(initArgs []string, field string) (string, bool) {
	argPrefix := "-backend-config=" + field + "="
	for _, arg := range initArgs {
		if value, ok := strings.CutPrefix(arg, argPrefix); ok {
			return value, true
		}
	}
	return "", false
}
