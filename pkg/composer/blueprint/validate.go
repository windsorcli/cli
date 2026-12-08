// The ValidateComposedBlueprint function checks the structure of a composed blueprint.
// It checks that the backend field names a declared terraform component.
// It checks that each kubernetes.io/tls secret has the tls.crt and tls.key data keys after facets merge.
// It checks the keys and the size of each flux system ConfigMap after facets merge.
// A failure wraps ErrBlueprintInvalid, which callers detect with errors.Is.

package blueprint

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// configMapMaxBytes is the largest data size of one ConfigMap.
const configMapMaxBytes = 1 << 20

// configMapSizeReportCount is the number of largest keys that a size error names.
const configMapSizeReportCount = 3

// =============================================================================
// Errors
// =============================================================================

// ErrBlueprintInvalid is the sentinel that wraps a structural error in a composed blueprint.
var ErrBlueprintInvalid = errors.New("invalid blueprint")

// =============================================================================
// Helpers
// =============================================================================

// ValidateComposedBlueprint returns an error if the backend field names a terraform component that does not exist,
// if a kubernetes.io/tls secret does not have both the tls.crt and tls.key data keys, or if a flux system ConfigMap
// is not valid. It accepts a nil blueprint and an empty backend field. The error has a remediation hint and wraps
// ErrBlueprintInvalid.
func ValidateComposedBlueprint(blueprint *blueprintv1alpha1.Blueprint) error {
	if blueprint == nil {
		return nil
	}
	if err := validateTLSSecrets(blueprint); err != nil {
		return err
	}
	if err := validateConfigMaps(blueprint); err != nil {
		return err
	}
	if blueprint.Backend == "" {
		return nil
	}

	for i := range blueprint.TerraformComponents {
		if blueprint.TerraformComponents[i].GetID() == blueprint.Backend {
			return nil
		}
	}

	return werror.New(
		fmt.Sprintf("invalid blueprint: backend names terraform component %q but no component with that ID is declared", blueprint.Backend),
		"Set backend to the ID of an existing terraform component, or remove the backend field to use no in-blueprint backend.",
		ErrBlueprintInvalid,
	)
}

// validateTLSSecrets returns an error for the first kubernetes.io/tls secret of a flux system that does not have
// both the tls.crt and tls.key data keys. It runs on merged secrets, so a facet can supply one key and another
// facet the other.
func validateTLSSecrets(blueprint *blueprintv1alpha1.Blueprint) error {
	for _, system := range blueprint.FluxSystems {
		for secretName, entry := range system.Secrets {
			if entry.Type != secretTypeTLS {
				continue
			}
			for _, key := range []string{"tls.crt", "tls.key"} {
				if _, ok := entry.Data[key]; !ok {
					return werror.New(
						fmt.Sprintf("invalid blueprint: secret %q in flux system %q has type %s but no %s data key", secretName, system.Name, secretTypeTLS, key),
						"Set both tls.crt and tls.key under data:.",
						ErrBlueprintInvalid,
					)
				}
			}
		}
	}
	return nil
}

// validateConfigMaps returns an error for the first flux system ConfigMap that has a key in both data and
// files, or whose data is larger than configMapMaxBytes. It runs on merged ConfigMaps, so the size counts
// the keys of all facets. A size error names the largest keys with their sizes.
func validateConfigMaps(blueprint *blueprintv1alpha1.Blueprint) error {
	for _, system := range blueprint.FluxSystems {
		for _, name := range slices.Sorted(maps.Keys(system.ConfigMaps)) {
			entry := system.ConfigMaps[name]
			for _, key := range slices.Sorted(maps.Keys(entry.FileData)) {
				if _, ok := entry.Data[key]; ok {
					return werror.New(
						fmt.Sprintf("invalid blueprint: configMap %q in flux system %q has key %q in both data and files", name, system.Name, key),
						"Rename the data key, or remove the file from the files pattern.",
						ErrBlueprintInvalid,
					)
				}
			}
			if err := validateConfigMapSize(system.Name, name, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateConfigMapSize returns an error when the keys and values of entry are larger than
// configMapMaxBytes. The error names the largest keys with their sizes.
func validateConfigMapSize(systemName, name string, entry blueprintv1alpha1.ConfigMapEntry) error {
	type keySize struct {
		key  string
		size int
	}
	var sizes []keySize
	total := 0
	for _, values := range []map[string]string{entry.Data, entry.FileData} {
		for key, value := range values {
			size := len(key) + len(value)
			sizes = append(sizes, keySize{key: key, size: size})
			total += size
		}
	}
	if total <= configMapMaxBytes {
		return nil
	}
	slices.SortFunc(sizes, func(a, b keySize) int {
		return cmp.Or(cmp.Compare(b.size, a.size), cmp.Compare(a.key, b.key))
	})
	largest := make([]string, 0, configMapSizeReportCount)
	for _, s := range sizes[:min(len(sizes), configMapSizeReportCount)] {
		largest = append(largest, fmt.Sprintf("%s (%d bytes)", s.key, s.size))
	}
	return werror.New(
		fmt.Sprintf("invalid blueprint: configMap %q in flux system %q has %d bytes of data, more than the limit of %d bytes. The largest keys are %s",
			name, systemName, total, configMapMaxBytes, strings.Join(largest, ", ")),
		"Remove files from the files patterns, or split the files into more ConfigMaps.",
		ErrBlueprintInvalid,
	)
}
