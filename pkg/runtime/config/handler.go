// ConfigHandler is where the CLI gets configuration for the current context. It picks the context,
// loads and merges that context's files into one map, and reads and writes values in it. The file
// formats themselves are handled by the typed, values, and workstation sources.

package config

import (
	"maps"
	"path/filepath"
	"strings"
	"sync"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Constants
// =============================================================================

// contextIDCharset is what GenerateContextID draws the random part of an id from.
const contextIDCharset = "abcdefghijklmnopqrstuvwxyz0123456789"

const (
	windsorDirName  = ".windsor"
	contextDirName  = "contexts"
	contextFileName = "context"
)

// =============================================================================
// Types
// =============================================================================

// ConfigHandler loads, saves, and reads the configuration of the current context.
type ConfigHandler interface {
	LoadConfig() error
	LoadConfigForContext(contextName string) error
	LoadConfigString(content string) error
	GetString(key string, defaultValue ...string) string
	GetTerraformBackendType() string
	GetInt(key string, defaultValue ...int) int
	GetBool(key string, defaultValue ...bool) bool
	GetStringSlice(key string, defaultValue ...[]string) []string
	GetStringMap(key string, defaultValue ...map[string]string) map[string]string
	Set(key string, value any) error
	Get(key string) any
	SaveConfig(overwrite ...bool) error
	SaveWorkstationState() error
	SetDefault(context cliconfig.Context) error
	GetHeader() *cliconfig.Context
	GetContext() string
	WithContext(name string) ConfigHandler
	IsDevMode(contextName string) bool
	SetContext(context string) error
	GetConfigRoot() (string, error)
	GetWindsorScratchPath() (string, error)
	GetBasePath() (string, error)
	Clean() error
	IsLoaded() bool
	GenerateContextID() error
	IsNewContext() (bool, error)
	LoadSchema(schemaPath string) error
	LoadSchemaFromBytes(schemaContent []byte) error
	GetSchema() map[string]any
	GetContextValues() (map[string]any, error)
	GetSetValues() map[string]any
	CheckRegistriesKeys() (bool, error)
	SetApplySchemaDefaults(enabled bool)
	GetSensitivePaths() []string
	IsSensitivePath(path string) bool
	ValidateContextValues() error
}

// configHandler is the ConfigHandler backed by YAML files and an optional schema.
type configHandler struct {
	shell           shell.Shell
	context         string
	loaded          bool
	shims           *Shims
	schemaValidator *SchemaValidator
	policy          *persistencePolicy
	typed           *typedSource
	values          *valuesSource
	workstation     *workstationSource
	data            map[string]any

	// rootEnvironment is the root file's environment map from the last load. SaveConfig leaves these
	// out of a full values.yaml write, so the context doesn't freeze the root values.
	rootEnvironment map[string]any

	// pendingOverrides and pendingDeletes are the changes SaveConfig patches into values.yaml.
	pendingOverrides map[string]any
	pendingDeletes   map[string]bool

	// applySchemaDefaults makes GetContextValues apply schema defaults in a test context too, which
	// otherwise skips them. The facet test runner sets it to compose a case the way production does.
	applySchemaDefaults bool

	// resolvedContext caches the context name that GetContext resolved.
	resolvedContext *contextCache

	// base caches the project's base directory; see GetBasePath.
	base *baseCache

	// stringSets remembers the strings Set converted; see reconvertStringSets.
	stringSets map[string]stringSet
}

// stringSet is a string that Set received at keys, and the value it stored instead.
type stringSet struct {
	keys    []string
	raw     string
	applied any
}

// contextCache holds GetContext's result and guards it and configHandler.context. It's a pointer
// so that WithContext can give its copy a cache of its own.
type contextCache struct {
	mu       sync.RWMutex
	resolved bool
	value    string
}

// baseCache holds the base directory of one project root. It's a pointer, so copies of the handler
// share what the original loaded.
type baseCache struct {
	mu   sync.Mutex
	root string
	path string
}

// =============================================================================
// Constructor
// =============================================================================

// NewConfigHandler returns a ConfigHandler with nothing loaded. It panics if shell is nil.
func NewConfigHandler(shell shell.Shell) ConfigHandler {
	if shell == nil {
		panic("shell is required")
	}

	handler := &configHandler{
		shell:           shell,
		shims:           NewShims(),
		data:            make(map[string]any),
		resolvedContext: &contextCache{},
		base:            &baseCache{},
	}

	handler.schemaValidator = NewSchemaValidator(shell)
	handler.schemaValidator.Shims = handler.shims
	handler.policy = newPersistencePolicy()
	handler.workstation = newWorkstationSource(handler.shims, handler.policy)
	handler.values = newValuesSource(handler.shims, handler.schemaValidator, handler.policy)
	handler.typed = newTypedSource(handler.shims)

	return handler
}

// =============================================================================
// Public Methods
// =============================================================================

// SetDefault merges context underneath the current data, so values already there win. That makes
// it safe to call before or after a load, and more than once.
func (c *configHandler) SetDefault(context cliconfig.Context) error {
	contextData, err := c.shims.YamlMarshal(context)
	if err != nil {
		return werror.Wrap(err, "error marshalling context")
	}

	var contextMap map[string]any
	if err := c.shims.YamlUnmarshal(contextData, &contextMap); err != nil {
		return werror.Wrap(err, "error decoding context")
	}

	c.data = c.deepMerge(contextMap, c.data)

	return nil
}

// GetHeader decodes the data into the v1alpha2 header, dropping unknown keys. It returns an empty
// header, not an error, if the data doesn't decode. With only docker.registries set, Registries
// holds those entries.
func (c *configHandler) GetHeader() *cliconfig.Context {
	contextData, err := c.shims.YamlMarshal(c.data)
	if err != nil {
		return &cliconfig.Context{}
	}

	var header cliconfig.Context
	if err := c.shims.YamlUnmarshal(contextData, &header); err != nil {
		return &cliconfig.Context{}
	}

	if len(header.Registries) == 0 && header.Docker != nil && len(header.Docker.Registries) > 0 {
		header.Registries = header.Docker.Registries
	}

	return &header
}

// GetContext returns the SetContext or WithContext override, else .windsor/context, else
// WINDSOR_CONTEXT, else "local". The file beats the variable so that windsor set context takes
// effect at once. The result is cached, so another process switching context won't affect this run.
func (c *configHandler) GetContext() string {
	if c.resolvedContext == nil {
		if c.context != "" {
			return c.context
		}
		return c.resolveContextFromFileOrEnv()
	}

	c.resolvedContext.mu.RLock()
	if c.context != "" {
		defer c.resolvedContext.mu.RUnlock()
		return c.context
	}
	if c.resolvedContext.resolved {
		defer c.resolvedContext.mu.RUnlock()
		return c.resolvedContext.value
	}
	c.resolvedContext.mu.RUnlock()

	c.resolvedContext.mu.Lock()
	defer c.resolvedContext.mu.Unlock()
	if c.context != "" {
		return c.context
	}
	if c.resolvedContext.resolved {
		return c.resolvedContext.value
	}

	c.resolvedContext.value = c.resolveContextFromFileOrEnv()
	c.resolvedContext.resolved = true
	return c.resolvedContext.value
}

// WithContext returns a copy of the handler pinned to name, without touching the filesystem. The
// data map is only cloned at the top level, so nested maps are shared with the receiver. Pending
// changes aren't copied, because they target the receiver's values.yaml.
func (c *configHandler) WithContext(name string) ConfigHandler {
	cp := *c
	cp.context = name
	cp.data = maps.Clone(c.data)
	cp.pendingOverrides = nil
	cp.pendingDeletes = nil
	cp.stringSets = nil
	cp.resolvedContext = &contextCache{}
	return &cp
}

// IsDevMode reports whether contextName is a dev context. A boolean "dev" value in the config
// wins, whatever the name; otherwise it's "local" or anything starting with "local-".
func (c *configHandler) IsDevMode(contextName string) bool {
	if devValue := c.Get("dev"); devValue != nil {
		if devBool, ok := devValue.(bool); ok {
			return devBool
		}
	}
	return contextName == "local" || strings.HasPrefix(contextName, "local-")
}

// SetContext switches the context in .windsor/context, in WINDSOR_CONTEXT, and on this handler.
// Other handlers that already resolved a context keep it. Loaded data isn't reloaded.
func (c *configHandler) SetContext(context string) error {
	projectRoot, err := c.shell.GetProjectRoot()
	if err != nil {
		return werror.Wrap(err, "error getting project root")
	}

	contextDirPath := filepath.Join(projectRoot, windsorDirName)
	if err := c.shims.MkdirAll(contextDirPath, 0755); err != nil {
		return werror.Wrap(err, "error ensuring context directory exists")
	}

	contextFilePath := filepath.Join(contextDirPath, contextFileName)
	err = c.shims.WriteFile(contextFilePath, []byte(context), 0644)
	if err != nil {
		return werror.Wrap(err, "error writing context to file")
	}

	if err := c.shims.Setenv("WINDSOR_CONTEXT", context); err != nil {
		return werror.Wrap(err, "error setting WINDSOR_CONTEXT environment variable")
	}

	if c.resolvedContext == nil {
		c.context = context
		return nil
	}

	c.resolvedContext.mu.Lock()
	c.context = context
	c.resolvedContext.mu.Unlock()

	return nil
}

// SetApplySchemaDefaults makes GetContextValues apply schema defaults even in a test context.
// Other contexts get them either way.
func (c *configHandler) SetApplySchemaDefaults(enabled bool) {
	c.applySchemaDefaults = enabled
}

// GetConfigRoot returns <base>/contexts/<context>, where base honors paths.base.
func (c *configHandler) GetConfigRoot() (string, error) {
	context := c.GetContext()

	projectRoot, err := c.shell.GetProjectRoot()
	if err != nil {
		return "", err
	}

	basePath, err := c.basePath(projectRoot)
	if err != nil {
		return "", err
	}
	return filepath.Join(basePath, contextDirName, context), nil
}

// GetBasePath returns the absolute base directory: the project root, or the root file's
// paths.base. It's cached until the next config load, so edits to paths.base aren't seen before.
func (c *configHandler) GetBasePath() (string, error) {
	projectRoot, err := c.shell.GetProjectRoot()
	if err != nil {
		return "", err
	}
	return c.basePath(projectRoot)
}

// GetWindsorScratchPath returns .windsor/contexts/<context> under the project root. paths.base
// doesn't move it.
func (c *configHandler) GetWindsorScratchPath() (string, error) {
	context := c.GetContext()
	projectRoot, err := c.shell.GetProjectRoot()
	if err != nil {
		return "", err
	}
	windsorScratchPath := filepath.Join(projectRoot, windsorDirName, contextDirName, context)
	return windsorScratchPath, nil
}

// Clean removes .terraform and .tfstate from the context's scratch directory. The cluster
// credentials in .kube and .talos stay; Project.PerformCleanup removes those.
func (c *configHandler) Clean() error {
	windsorScratchPath, err := c.GetWindsorScratchPath()
	if err != nil {
		return werror.Wrap(err, "error getting windsor scratch path")
	}

	dirsToDelete := []string{".terraform", ".tfstate"}

	for _, dir := range dirsToDelete {
		path := filepath.Join(windsorScratchPath, dir)
		if _, err := c.shims.Stat(path); err == nil {
			if err := c.shims.RemoveAll(path); err != nil {
				return werror.Wrap(err, "error deleting %s", path)
			}
		}
	}

	return nil
}

// IsLoaded reports whether a load found a root windsor.yaml, a context file or values.yaml, or took
// a non-empty string. The root file alone counts, and workstation.yaml alone doesn't.
func (c *configHandler) IsLoaded() bool {
	return c.loaded
}

// GenerateContextID sets "id" to "w" plus 7 random characters, unless one is already set.
func (c *configHandler) GenerateContextID() error {
	if c.GetString("id") != "" {
		return nil
	}

	b := make([]byte, 7)
	if _, err := c.shims.CryptoRandRead(b); err != nil {
		return werror.Wrap(err, "failed to generate random context ID")
	}

	for i := range b {
		b[i] = contextIDCharset[int(b[i])%len(contextIDCharset)]
	}

	id := "w" + string(b)
	return c.Set("id", id)
}

// =============================================================================
// Private Methods
// =============================================================================

// resolveContextFromFileOrEnv returns the context from the file, the variable, or "local". Errors
// reading the project root or the file are ignored.
func (c *configHandler) resolveContextFromFileOrEnv() string {
	if c.shell != nil {
		projectRoot, err := c.shell.GetProjectRoot()
		if err == nil {
			contextFilePath := filepath.Join(projectRoot, windsorDirName, contextFileName)
			data, err := c.shims.ReadFile(contextFilePath)
			if err == nil {
				if fileContext := strings.TrimSpace(string(data)); fileContext != "" {
					return fileContext
				}
			}
		}
	}

	if envContext := c.shims.Getenv("WINDSOR_CONTEXT"); envContext != "" {
		return envContext
	}

	return "local"
}

// convertInterfaceMap turns a map[any]any into a map[string]any, dropping non-string keys. It
// doesn't descend into slices or into maps that are already map[string]any.
func (c *configHandler) convertInterfaceMap(m map[any]any) map[string]any {
	result := make(map[string]any)
	for k, v := range m {
		strKey, ok := k.(string)
		if !ok {
			continue
		}

		switch val := v.(type) {
		case map[any]any:
			result[strKey] = c.convertInterfaceMap(val)
		case map[string]any:
			result[strKey] = val
		default:
			result[strKey] = val
		}
	}
	return result
}

// deepMerge returns base with overlay on top. Maps merge key by key and anything else, slices
// included, is replaced. The result can share nested values with either input.
func (c *configHandler) deepMerge(base, overlay map[string]any) map[string]any {
	result := maps.Clone(base)
	for k, overlayValue := range overlay {
		if baseValue, exists := result[k]; exists {
			if baseMap, baseIsMap := baseValue.(map[string]any); baseIsMap {
				if overlayMap, overlayIsMap := overlayValue.(map[string]any); overlayIsMap {
					result[k] = c.deepMerge(baseMap, overlayMap)
					continue
				}
			}
		}
		result[k] = overlayValue
	}
	return result
}

// Ensure configHandler implements ConfigHandler
var _ ConfigHandler = (*configHandler)(nil)
