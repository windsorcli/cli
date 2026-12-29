package config

import (
	"runtime"
	"strings"
)

// The ConfigResolver is an effective-values materialization component for runtime config.
// It provides schema/data merge and ordered derivation of workstation and cluster defaults,
// The ConfigResolver keeps domain-specific default synthesis in one canonical mechanism,
// and avoids indirection-heavy resolver object models while preserving deterministic behavior.

// =============================================================================
// Public Methods
// =============================================================================

// GetContextValues returns the current config data merged over the schema defaults.
// Without a schema, it returns only the loaded data.
// The result is a deep copy, so a change to it does not change the stored config.
// It sets workstation.arch from this machine only for a local cluster, as applyWorkstationDefaults describes.
// It sets cluster.controlplanes.nodes and cluster.workers.nodes to empty maps, so expressions can read them.
// When the data sets only docker.registries, it also sets registries to a copy of that map.
// A test context gets no schema defaults, unless SetApplySchemaDefaults(true) was called.
func (c *configHandler) GetContextValues() (map[string]any, error) {
	result := make(map[string]any)

	contextName := c.GetContext()
	skipSchemaDefaults := (contextName == "test" || strings.HasPrefix(contextName, "test-")) && !c.applySchemaDefaults
	if !skipSchemaDefaults && c.schemaValidator != nil && c.schemaValidator.Schema != nil {
		defaults, err := c.schemaValidator.GetSchemaDefaults()
		if err == nil && defaults != nil {
			result = c.deepMerge(result, defaults)
		}
	}

	result = deepCopyValue(c.deepMerge(result, c.data)).(map[string]any)
	c.applyPlatformDerivedDefaults(result)
	c.applyWorkstationDefaults(result)
	c.ensureClusterStructure(result)
	mergeRegistries(result)

	return result, nil
}

// GetSetValues returns a deep copy of the values the operator has explicitly set (values.yaml,
// context, workstation), without schema defaults or derived values. Composition pins these above
// facet config so an operator's explicit value wins over a facet's — including a downstream facet's.
// When the data sets only docker.registries, the copy also sets registries to that map.
func (c *configHandler) GetSetValues() map[string]any {
	values := deepCopyValue(c.data).(map[string]any)
	mergeRegistries(values)
	return values
}

// =============================================================================
// Private Methods
// =============================================================================

// applyPlatformDerivedDefaults injects derived platform defaults into effective values without mutating stored config.
func (c *configHandler) applyPlatformDerivedDefaults(values map[string]any) {
	platform := ""
	if p, ok := getValueByPathFromMap(values, parsePath("platform")).(string); ok {
		platform = p
	}

	switch platform {
	case "docker", "incus", "metal", "hetzner", "omni", "hyperv", "vsphere", "proxmox", "nutanix":
		c.setDerivedValueIfMissing(values, "cluster.driver", "talos")
	case "aws":
		c.setDerivedValueIfMissing(values, "cluster.driver", "eks")
	case "azure":
		c.setDerivedValueIfMissing(values, "cluster.driver", "aks")
	case "gcp":
		c.setDerivedValueIfMissing(values, "cluster.driver", "gke")
	}
}

// setDerivedValueIfMissing writes a derived value only when the path is not already present.
func (c *configHandler) setDerivedValueIfMissing(values map[string]any, path string, value any) {
	pathKeys := parsePath(path)
	if hasValueAtPath(values, pathKeys) {
		return
	}
	setValueInMap(values, pathKeys, value)
}

// applyWorkstationDefaults materializes workstation defaults required by runtime consumers.
// It adds the workstation map when the values have none, so expressions can read it.
// It sets workstation.arch to the CPU architecture of this machine only for a local cluster.
// A cluster is local when the platform is docker or incus, or when workstation.runtime is set.
// A remote cluster can have a different CPU architecture, so the value stays unset. An explicit value stays.
func (c *configHandler) applyWorkstationDefaults(values map[string]any) {
	workstationMap, _ := values["workstation"].(map[string]any)
	if workstationMap == nil {
		workstationMap = make(map[string]any)
		values["workstation"] = workstationMap
	}
	if _, exists := workstationMap["arch"]; exists {
		return
	}
	platform, _ := values["platform"].(string)
	workstationRuntime, _ := workstationMap["runtime"].(string)
	if platform != "docker" && platform != "incus" && workstationRuntime == "" {
		return
	}

	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "arm64"
	}
	workstationMap["arch"] = arch
}

// ensureClusterStructure initializes cluster/controlplanes/workers map shape for evaluators.
func (c *configHandler) ensureClusterStructure(values map[string]any) {
	clusterMap, ok := values["cluster"].(map[string]any)
	if !ok {
		if _, exists := values["cluster"]; !exists || values["cluster"] == nil {
			clusterMap = map[string]any{
				"controlplanes": map[string]any{
					"nodes": make(map[string]any),
				},
				"workers": map[string]any{
					"nodes": make(map[string]any),
				},
			}
			values["cluster"] = clusterMap
		}
		return
	}

	controlplanesMap, controlplanesIsMap := clusterMap["controlplanes"].(map[string]any)
	if !controlplanesIsMap || controlplanesMap == nil {
		controlplanesMap = map[string]any{}
		clusterMap["controlplanes"] = controlplanesMap
	}
	if _, exists := controlplanesMap["nodes"]; !exists {
		controlplanesMap["nodes"] = make(map[string]any)
	}

	workersMap, workersIsMap := clusterMap["workers"].(map[string]any)
	if !workersIsMap || workersMap == nil {
		workersMap = map[string]any{}
		clusterMap["workers"] = workersMap
	}
	if _, exists := workersMap["nodes"]; !exists {
		workersMap["nodes"] = make(map[string]any)
	}
}
