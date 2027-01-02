// Loading and saving for the ConfigHandler. A load merges these into one map, later ones winning:
// the root file's environment, its context entry (v1alpha1), the context's windsor.yaml,
// workstation.yaml, then values.yaml. Saves write only values.yaml and workstation.yaml.

package config

import (
	"fmt"
	"path/filepath"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Public Methods
// =============================================================================

// LoadConfigString merges YAML from a string into the data; if it has a contexts entry for the
// current context, only that entry is merged. It's meant for tests. Empty content does nothing,
// and no schema validation runs.
func (c *configHandler) LoadConfigString(content string) error {
	if content == "" {
		return nil
	}

	var dataMap map[string]any
	if err := c.shims.YamlUnmarshal([]byte(content), &dataMap); err != nil {
		return werror.Wrap(err, "error unmarshalling yaml")
	}

	contextName := c.GetContext()

	if contexts, ok := dataMap["contexts"]; ok {
		var contextsMap map[string]any
		switch v := contexts.(type) {
		case map[string]any:
			contextsMap = v
		case map[any]any:
			contextsMap = make(map[string]any)
			for k, val := range v {
				if strKey, ok := k.(string); ok {
					contextsMap[strKey] = val
				}
			}
		}

		if contextsMap != nil {
			if contextData, ok := contextsMap[contextName]; ok {
				var contextMap map[string]any
				switch v := contextData.(type) {
				case map[string]any:
					contextMap = v
				case map[any]any:
					contextMap = c.convertInterfaceMap(v)
				}

				if contextMap != nil {
					c.data = c.deepMerge(c.data, contextMap)
					convertV1alpha1(c.data)
					c.loaded = true
					return nil
				}
			}
		}
	}

	c.data = c.deepMerge(c.data, dataMap)
	convertV1alpha1(c.data)
	c.loaded = true

	return nil
}

// LoadConfig loads the current context. See LoadConfigForContext.
func (c *configHandler) LoadConfig() error {
	if c.shell == nil {
		return fmt.Errorf("shell not initialized")
	}
	return c.LoadConfigForContext(c.GetContext())
}

// LoadConfigForContext merges contextName's files over the data already held, without switching
// context. Reuse a handler across contexts and values carry over. An invalid values.yaml only
// prints a warning and is still loaded.
func (c *configHandler) LoadConfigForContext(contextName string) error {
	if c.shell == nil {
		return fmt.Errorf("shell not initialized")
	}
	projectRoot, err := c.shell.GetProjectRoot()
	if err != nil {
		return werror.Wrap(err, "error retrieving project root")
	}

	hasLoadedFiles := false

	basePath, err := c.loadBasePath(projectRoot)
	if err != nil {
		return err
	}

	if c.schemaValidator != nil && c.schemaValidator.Schema == nil {
		schemaPath := filepath.Join(basePath, "contexts", "_template", "schema.yaml")
		if _, err := c.shims.Stat(schemaPath); err == nil {
			if err := c.LoadSchema(schemaPath); err != nil {
				return werror.Wrap(err, "error loading schema")
			}
		}
	}

	rootValues, rootLoaded, err := c.typed.LoadRoot(projectRoot, basePath, contextName)
	if err != nil {
		return err
	}
	if rootLoaded {
		hasLoadedFiles = true
	}
	rootEnvironment, err := c.typed.LoadRootEnvironment(projectRoot)
	if err != nil {
		return err
	}
	c.rootEnvironment = nil
	if rootEnvironment != nil {
		c.rootEnvironment, _ = rootEnvironment["environment"].(map[string]any)
		c.data = c.deepMerge(c.data, rootEnvironment)
	}
	if rootValues != nil {
		c.data = c.deepMerge(c.data, rootValues)
	}

	contextValues, contextLoaded, err := c.typed.LoadContext(basePath, contextName)
	if err != nil {
		return err
	}
	if contextLoaded {
		hasLoadedFiles = true
	}
	if contextValues != nil {
		c.data = c.deepMerge(c.data, contextValues)
	}

	workstationValues, _, err := c.workstation.Load(projectRoot, contextName)
	if err != nil {
		return err
	}
	if workstationValues != nil {
		c.data = c.deepMerge(c.data, workstationValues)
	}

	valuesData, valuesLoaded, err := c.values.Load(basePath, contextName)
	if err != nil {
		return err
	}
	if valuesLoaded {
		hasLoadedFiles = true
	}
	if valuesData != nil {
		c.data = c.deepMerge(c.data, valuesData)
	}
	convertV1alpha1(c.data)

	if hasLoadedFiles {
		c.loaded = true
	}

	return nil
}

// IsNewContext reports whether the current context has no root file entry, context windsor.yaml,
// or values.yaml. workstation.yaml doesn't count. Call it before SaveConfig.
func (c *configHandler) IsNewContext() (bool, error) {
	if c.shell == nil {
		return false, fmt.Errorf("shell not initialized")
	}
	projectRoot, err := c.shell.GetProjectRoot()
	if err != nil {
		return false, werror.Wrap(err, "error retrieving project root")
	}
	contextName := c.GetContext()
	basePath, err := c.basePath(projectRoot)
	if err != nil {
		return false, err
	}

	rootValues, _, err := c.typed.LoadRoot(projectRoot, basePath, contextName)
	if err != nil {
		return false, err
	}
	if rootValues != nil {
		return false, nil
	}
	_, contextLoaded, err := c.typed.LoadContext(basePath, contextName)
	if err != nil {
		return false, err
	}
	if contextLoaded {
		return false, nil
	}
	_, valuesLoaded, err := c.values.Load(basePath, contextName)
	if err != nil {
		return false, err
	}
	return !valuesLoaded, nil
}

// SaveConfig writes values.yaml: in full if missing, else patched with pending changes when
// overwrite is true, else not at all. Outside global mode it also creates a missing root
// windsor.yaml. Pending changes are cleared only once written.
func (c *configHandler) SaveConfig(overwrite ...bool) error {
	if c.shell == nil {
		return fmt.Errorf("shell not initialized")
	}

	shouldOverwrite := false
	if len(overwrite) > 0 {
		shouldOverwrite = overwrite[0]
	}

	projectRoot, err := c.shell.GetProjectRoot()
	if err != nil {
		return werror.Wrap(err, "error retrieving project root")
	}

	if !c.shell.IsGlobal() {
		if err := c.typed.EnsureRoot(projectRoot); err != nil {
			return err
		}
	}

	basePath, err := c.basePath(projectRoot)
	if err != nil {
		return err
	}

	deletes := make([]string, 0, len(c.pendingDeletes))
	for key := range c.pendingDeletes {
		deletes = append(deletes, key)
	}

	wrote, err := c.values.Save(
		basePath,
		c.GetContext(),
		c.dataWithoutRootEnvironment(),
		c.pendingOverrides,
		deletes,
		shouldOverwrite,
		c.getPersistencePolicyInput(),
	)
	if err != nil {
		return err
	}
	if wrote {
		c.pendingOverrides = nil
		c.pendingDeletes = nil
	}

	return nil
}

// dataWithoutRootEnvironment drops environment entries that just repeat the root file, unless Set
// wrote them. Without a root environment it returns c.data itself, not a copy.
func (c *configHandler) dataWithoutRootEnvironment() map[string]any {
	if len(c.rootEnvironment) == 0 {
		return c.data
	}
	environment, _ := c.data["environment"].(map[string]any)
	if environment == nil {
		return c.data
	}
	pending, _ := c.pendingOverrides["environment"].(map[string]any)
	kept := make(map[string]any, len(environment))
	for name, value := range environment {
		rootValue, fromRoot := c.rootEnvironment[name]
		_, set := pending[name]
		if fromRoot && rootValue == value && !set {
			continue
		}
		kept[name] = value
	}
	data := make(map[string]any, len(c.data))
	for key, value := range c.data {
		data[key] = value
	}
	if len(kept) == 0 {
		delete(data, "environment")
	} else {
		data["environment"] = kept
	}
	return data
}

// SaveWorkstationState writes workstation.yaml: the workstation block, plus platform and
// network.cidr_block in dev mode or with a workstation runtime. With none of those, it deletes the
// file.
func (c *configHandler) SaveWorkstationState() error {
	if c.shell == nil {
		return fmt.Errorf("shell not initialized")
	}
	projectRoot, err := c.shell.GetProjectRoot()
	if err != nil {
		return werror.Wrap(err, "error retrieving project root")
	}
	return c.workstation.Save(
		projectRoot,
		c.GetContext(),
		c.data,
		c.getPersistencePolicyInput(),
	)
}

// =============================================================================
// Private Methods
// =============================================================================

// loadBasePath reads and validates paths.base from the root file, and caches the result.
func (c *configHandler) loadBasePath(projectRoot string) (string, error) {
	basePath, err := c.typed.LoadBasePath(projectRoot)
	if err != nil {
		return "", err
	}
	if c.base != nil {
		c.base.mu.Lock()
		c.base.root, c.base.path = projectRoot, basePath
		c.base.mu.Unlock()
	}
	return basePath, nil
}

// basePath returns the cached base directory of projectRoot, loading it if needed.
func (c *configHandler) basePath(projectRoot string) (string, error) {
	if c.base != nil {
		c.base.mu.Lock()
		root, stored := c.base.root, c.base.path
		c.base.mu.Unlock()
		if stored != "" && root == projectRoot {
			return stored, nil
		}
	}
	return c.loadBasePath(projectRoot)
}

// getPersistencePolicyInput gathers what the persistence policy needs to know about the context.
func (c *configHandler) getPersistencePolicyInput() persistencePolicyInput {
	contextName := c.GetContext()
	return persistencePolicyInput{
		IsDevMode:          c.IsDevMode(contextName),
		WorkstationRuntime: c.GetString("workstation.runtime"),
	}
}
