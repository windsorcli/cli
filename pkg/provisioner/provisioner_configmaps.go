// The ConfigMap methods of the Provisioner resolve the ConfigMaps of flux systems.
// It provides ResolveConfigMaps, which merges the data and the file contents of each entry.
// PlaceResources writes the result into the target namespaces together with the secrets.
// A ConfigMap value never goes through the secret masks of the shell.

package provisioner

import (
	"fmt"
	"slices"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Types
// =============================================================================

// ResolvedConfigMaps maps an owning kustomization name to its ConfigMaps, keyed by ConfigMap name.
type ResolvedConfigMaps map[string]map[string]ResolvedConfigMap

// ResolvedConfigMap is one ConfigMap ready to place. An empty Namespaces uses the namespace of the owner.
type ResolvedConfigMap struct {
	Namespaces []string
	Data       map[string]string
}

// =============================================================================
// Public Methods
// =============================================================================

// ResolveConfigMaps returns the ConfigMaps of every enabled flux system, keyed by the owning kustomization.
// It merges the data values and the file contents of each entry, and a file key replaces a data key.
// An entry with no keys still resolves, so Windsor places an empty ConfigMap. A data value that still
// holds an expression returns an error with a remediation hint.
func (i *Provisioner) ResolveConfigMaps(blueprint *blueprintv1alpha1.Blueprint) (ResolvedConfigMaps, error) {
	if blueprint == nil {
		return nil, fmt.Errorf("blueprint not provided")
	}
	resolved := make(ResolvedConfigMaps)
	for _, k := range withCrdLayer(blueprint).Kustomizations {
		if k.IsDisabled() {
			continue
		}
		for name, entry := range k.ConfigMaps {
			for key, value := range entry.Data {
				if evaluator.ContainsExpression(value) {
					return nil, werror.New(fmt.Sprintf("ConfigMap %q key %q has an expression that did not resolve: %s", name, key, value),
						"Make sure that the expression can resolve, for example after terraform applies, or add a ?? default.", nil)
				}
			}
			if resolved[k.Name] == nil {
				resolved[k.Name] = make(map[string]ResolvedConfigMap)
			}
			resolved[k.Name][name] = ResolvedConfigMap{
				Namespaces: slices.Clone(entry.Namespaces),
				Data:       entry.ComposedData(),
			}
		}
	}
	return resolved, nil
}
