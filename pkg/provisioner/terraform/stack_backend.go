// The backend functions of the TerraformStack handle a change of the kubernetes backend namespace
// or secret suffix and the turn-on of terraform.backend.auto_prefix.
// A write operation moves the state of a component with terraform init -migrate-state.
// A plan reads the state from the namespace in the backend pointer and writes nothing to the cluster.

package terraform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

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

// backendConfigDrift compares the backend pointer of a component with backendArgs. location means that
// the state is somewhere else, so -reconfigure would leave it behind. settings means that the access
// to it changed. A removed location field counts, but a removed setting doesn't. Both are false when
// the pointer is missing or names another backend type.
func (s *TerraformStack) backendConfigDrift(terraformVars map[string]string, backendArgs []string, componentDir string) (location, settings bool) {
	pointerPath := s.backendPointerPath(terraformVars)
	if pointerPath == "" {
		return false, false
	}
	data, err := s.shims.ReadFile(pointerPath)
	if err != nil {
		return false, false
	}
	var pointer struct {
		Backend struct {
			Type   string         `json:"type"`
			Config map[string]any `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(data, &pointer); err != nil || pointer.Backend.Type == "" || pointer.Backend.Type != s.runtime.ConfigHandler.GetTerraformBackendType() {
		return false, false
	}
	locationFields, known := locationBackendFields[pointer.Backend.Type]
	if !known {
		return false, false
	}
	location = s.stateLocationDiffers(pointer.Backend.Type, pointer.Backend.Config, backendArgs, componentDir)
	counts := map[string]int{}
	values := map[string]string{}
	for _, arg := range backendArgs {
		setting, isBackendConfig := strings.CutPrefix(arg, "-backend-config=")
		field, value, hasValue := strings.Cut(setting, "=")
		if !isBackendConfig || !hasValue || strings.Contains(field, ".") {
			continue
		}
		counts[field]++
		values[field] = value
	}
	for field, value := range values {
		if counts[field] != 1 || locationFields[field] {
			continue
		}
		switch current := pointer.Backend.Config[field].(type) {
		case nil:
			settings = true
		case string:
			settings = settings || !sameBackendValue(current, value, componentDir)
		case bool:
			settings = settings || strconv.FormatBool(current) != value
		case float64:
			settings = settings || strconv.FormatFloat(current, 'f', -1, 64) != value
		}
	}
	return location, settings
}

// stateLocationDiffers reports whether a location field of the backend type differs between the
// pointer config and backendArgs. An unset field equals an empty one, and an unset kubernetes
// namespace is "default". Only the local backend compares paths, because an object key with "//" or
// ".." names another object.
func (s *TerraformStack) stateLocationDiffers(backendType string, config map[string]any, backendArgs []string, componentDir string) bool {
	values := s.backendArgValues(backendArgs)
	for field := range locationBackendFields[backendType] {
		var node any = config
		for _, name := range strings.Split(field, ".") {
			parent, _ := node.(map[string]any)
			node = parent[name]
		}
		current, _ := node.(string)
		configured := values[field]
		if backendType == "kubernetes" && field == "namespace" {
			current, configured = cmp.Or(current, "default"), cmp.Or(configured, "default")
		}
		if current == configured || (backendType == "local" && current != "" && configured != "" && sameBackendValue(current, configured, componentDir)) {
			continue
		}
		return true
	}
	return false
}

// backendArgValues returns the string values that the -backend-config arguments set, also those in a
// backend.tfvars file. The last value of a field wins, as in terraform. The field of a nested value
// has a dot, such as endpoints.s3. Terraform reports the errors of the file, so they're ignored here.
func (s *TerraformStack) backendArgValues(backendArgs []string) map[string]string {
	values := map[string]string{}
	var add func(field string, value cty.Value)
	add = func(field string, value cty.Value) {
		switch {
		case value.IsNull() || !value.IsKnown():
		case value.Type() == cty.String:
			values[field] = value.AsString()
		case value.Type().IsObjectType():
			for name, nested := range value.AsValueMap() {
				add(field+"."+name, nested)
			}
		}
	}
	for _, arg := range backendArgs {
		setting, ok := strings.CutPrefix(arg, "-backend-config=")
		if !ok {
			continue
		}
		if field, value, ok := strings.Cut(setting, "="); ok {
			values[field] = value
			continue
		}
		data, err := s.shims.ReadFile(setting)
		if err != nil {
			continue
		}
		file, _ := hclsyntax.ParseConfig(data, setting, hcl.InitialPos)
		if file == nil {
			continue
		}
		attributes, _ := file.Body.JustAttributes()
		for name, attribute := range attributes {
			value, _ := attribute.Expr.Value(nil)
			add(name, value)
		}
	}
	return values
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
// change of one of them needs a state move, so initComponent leaves it to the namespace and key
// handling or to terraform, which refuses it. Any other field only tells terraform how to reach
// the same state, so a change of it needs -reconfigure and no state copy. A backend type that is not
// in the list gets no drift check.
var locationBackendFields = map[string]map[string]bool{
	"kubernetes": {"namespace": true, "secret_suffix": true},
	"s3":         {"bucket": true, "key": true, "region": true, "endpoint": true, "endpoints.s3": true, "workspace_key_prefix": true},
	"azurerm":    {"storage_account_name": true, "container_name": true, "key": true, "resource_group_name": true, "subscription_id": true, "environment": true, "endpoint": true},
	"gcs":        {"bucket": true, "prefix": true, "storage_custom_endpoint": true},
	"local":      {"path": true, "workspace_dir": true},
}

// stateLocationError adds a hint to the error of an init that terraform refused because the state
// location changed. Terraform offers -reconfigure there, which leaves the state behind. applyMoves
// means that windsor apply moves the state. The manual command needs -force-copy, because windsor
// exec gives terraform no stdin for the prompt.
func stateLocationError(component *blueprintv1alpha1.TerraformComponent, command string, applyMoves bool, err error) error {
	if werror.Find(err) != nil {
		return err
	}
	hint := "The state location in the backend config changed. Run windsor apply to move the state."
	if !applyMoves {
		hint = fmt.Sprintf("The state location in the backend config changed. To keep the state where it is, restore the old value. "+
			"To move the state, run 'windsor exec -- %s init -migrate-state -force-copy' in %s. "+
			"That command replaces a state that the new location already holds. "+
			"Do not use -reconfigure, because it does not copy the state.", command, component.FullPath)
	}
	return werror.New(err.Error(), hint, err)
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
