package config

import (
	"runtime"
	"strings"
)

// Builds the effective values that expressions and facets see: schema defaults, then loaded data,
// then a few derived defaults.

// =============================================================================
// Public Methods
// =============================================================================

// GetContextValues returns a deep copy of the data over the schema defaults, plus derived defaults
// and empty cluster node maps. Test contexts skip schema defaults unless SetApplySchemaDefaults is
// on, and an error reading the defaults is ignored.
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

// GetSetValues returns a deep copy of the held data, without schema or derived defaults, so that
// composition can pin it above facet config. Anything SetDefault merged counts as set.
func (c *configHandler) GetSetValues() map[string]any {
	values := deepCopyValue(c.data).(map[string]any)
	mergeRegistries(values)
	return values
}

// =============================================================================
// Private Methods
// =============================================================================

// applyPlatformDerivedDefaults fills in cluster.driver from the platform, if it's unset.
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

// setDerivedValueIfMissing sets path only if it's absent. An explicit nil counts as present.
func (c *configHandler) setDerivedValueIfMissing(values map[string]any, path string, value any) {
	pathKeys := parsePath(path)
	if hasValueAtPath(values, pathKeys) {
		return
	}
	setValueInMap(values, pathKeys, value)
}

// applyWorkstationDefaults ensures a workstation map exists and, when workstation.runtime is set,
// defaults arch to this machine's. Without a runtime arch stays unset, since the cluster runs on
// other machines.
func (c *configHandler) applyWorkstationDefaults(values map[string]any) {
	workstationMap, _ := values["workstation"].(map[string]any)
	if workstationMap == nil {
		workstationMap = make(map[string]any)
		values["workstation"] = workstationMap
	}
	if _, exists := workstationMap["arch"]; exists {
		return
	}
	if workstationRuntime, _ := workstationMap["runtime"].(string); workstationRuntime == "" {
		return
	}

	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "arm64"
	}
	workstationMap["arch"] = arch
}

// ensureClusterStructure makes sure cluster.controlplanes.nodes and cluster.workers.nodes exist for
// expressions to read. A cluster value that isn't a map is left alone.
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
