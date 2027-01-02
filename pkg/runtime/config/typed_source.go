package config

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/internal/werror"
)

// Reads the root windsor.yaml and the context windsor.yaml files, and converts v1alpha1 values to
// the v1alpha2 header. v1alpha1 forms are only ever read, never written.

// =============================================================================
// Types
// =============================================================================

// typedSource reads the windsor.yaml files and creates the root one.
type typedSource struct {
	shims *Shims
}

// =============================================================================
// Constructor
// =============================================================================

// newTypedSource returns a typedSource that reads files through shims.
func newTypedSource(shims *Shims) *typedSource {
	if shims == nil {
		shims = NewShims()
	}

	return &typedSource{
		shims: shims,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// LoadRoot returns the context's entry in a v1alpha1 or unversioned root file. A v1alpha2 file
// returns nil values and is validated; it can't sit beside context windsor.yaml files. Any other
// version fails, and a file that can't be statted counts as missing.
func (s *typedSource) LoadRoot(projectRoot, basePath, contextName string) (map[string]any, bool, error) {
	rootConfigPath := filepath.Join(projectRoot, "windsor.yaml")
	if _, err := s.shims.Stat(rootConfigPath); err != nil {
		return nil, false, nil
	}

	fileData, err := s.shims.ReadFile(rootConfigPath)
	if err != nil {
		return nil, false, werror.Wrap(err, "error reading root config file")
	}

	var rootKeys map[string]any
	if err := s.shims.YamlUnmarshal(fileData, &rootKeys); err != nil {
		return nil, false, werror.Wrap(err, "error unmarshalling root config")
	}

	version, hasVersion := rootKeys["version"]
	switch {
	case !hasVersion || version == "v1alpha1":
	case version == v1alpha2.Version:
		if err := s.validateRoot(rootConfigPath, fileData, rootKeys); err != nil {
			return nil, false, err
		}
		if err := s.rejectContextFiles(rootConfigPath, basePath); err != nil {
			return nil, false, err
		}
		return nil, true, nil
	default:
		return nil, false, werror.New(
			fmt.Sprintf("The root file %s has the version %v. The CLI supports v1alpha1 and v1alpha2.", rootConfigPath, version),
			"Set version to v1alpha2, or run 'windsor migrate' to convert a v1alpha1 project.", nil)
	}

	var rootConfig struct {
		Contexts map[string]map[string]any `yaml:"contexts"`
	}
	if err := s.shims.YamlUnmarshal(fileData, &rootConfig); err != nil {
		return nil, false, werror.Wrap(err, "error unmarshalling root config")
	}

	return rootConfig.Contexts[contextName], true, nil
}

// LoadRootEnvironment returns a v1alpha2 root file's environment as a {"environment": ...} layer,
// or nil. It doesn't validate the file; that's LoadRoot's job.
func (s *typedSource) LoadRootEnvironment(projectRoot string) (map[string]any, error) {
	rootConfigPath := filepath.Join(projectRoot, "windsor.yaml")
	if _, err := s.shims.Stat(rootConfigPath); err != nil {
		return nil, nil
	}
	fileData, err := s.shims.ReadFile(rootConfigPath)
	if err != nil {
		return nil, werror.Wrap(err, "error reading root config file")
	}
	var root v1alpha2.Root
	if err := s.shims.YamlUnmarshal(fileData, &root); err != nil {
		return nil, werror.Wrap(err, "error unmarshalling root config")
	}
	if root.Version != v1alpha2.Version || len(root.Environment) == 0 {
		return nil, nil
	}
	environment := make(map[string]any, len(root.Environment))
	for name, value := range root.Environment {
		environment[name] = value
	}
	return map[string]any{"environment": environment}, nil
}

// LoadBasePath returns the project root, or the v1alpha2 root file's paths.base under it. The base
// must be a relative subdirectory outside .windsor that doesn't escape the root through "..", or a
// symlink.
func (s *typedSource) LoadBasePath(projectRoot string) (string, error) {
	rootPath := filepath.Join(projectRoot, "windsor.yaml")
	data, err := s.shims.ReadFile(rootPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return projectRoot, nil
		}
		return "", werror.Wrap(err, "error reading root config file")
	}
	var root v1alpha2.Root
	if err := s.shims.YamlUnmarshal(data, &root); err != nil {
		return "", werror.Wrap(err, "error unmarshalling root config")
	}
	if root.Version != v1alpha2.Version || root.Paths == nil || root.Paths.Base == "" {
		return projectRoot, nil
	}
	if err := validateBase(root.Paths.Base); err != nil {
		return "", werror.New(fmt.Sprintf("The paths.base of %s is invalid. %s", rootPath, err), "Set a relative directory inside the project, or remove the key.", err)
	}
	base := filepath.Join(projectRoot, filepath.FromSlash(root.Paths.Base))
	if err := s.checkBaseSymlinks(projectRoot, base); err != nil {
		return "", werror.New(fmt.Sprintf("The paths.base of %s is invalid. %s", rootPath, err), "Set a relative directory inside the project, or remove the key.", err)
	}
	return base, nil
}

// LoadContext reads the context's windsor.yaml, or windsor.yml if there's no .yaml. The bool
// reports whether a file was found, and is true even if reading it failed.
func (s *typedSource) LoadContext(basePath, contextName string) (map[string]any, bool, error) {
	contextConfigDir := filepath.Join(basePath, "contexts", contextName)
	yamlPath := filepath.Join(contextConfigDir, "windsor.yaml")
	ymlPath := filepath.Join(contextConfigDir, "windsor.yml")

	var contextConfigPath string
	if _, err := s.shims.Stat(yamlPath); err == nil {
		contextConfigPath = yamlPath
	} else if _, err := s.shims.Stat(ymlPath); err == nil {
		contextConfigPath = ymlPath
	}

	if contextConfigPath == "" {
		return nil, false, nil
	}

	fileData, err := s.shims.ReadFile(contextConfigPath)
	if err != nil {
		return nil, true, werror.Wrap(err, "error reading context config file")
	}

	var contextMap map[string]any
	if err := s.shims.YamlUnmarshal(fileData, &contextMap); err != nil {
		return nil, true, werror.Wrap(err, "error unmarshalling context yaml")
	}

	return contextMap, true, nil
}

// EnsureRoot writes a root windsor.yaml holding only the version, if none exists.
func (s *typedSource) EnsureRoot(projectRoot string) error {
	rootConfigPath := filepath.Join(projectRoot, "windsor.yaml")
	if _, err := s.shims.Stat(rootConfigPath); err == nil {
		return nil
	}

	rootConfig := map[string]any{
		"version": v1alpha2.Version,
	}
	rootData, err := s.shims.YamlMarshal(rootConfig)
	if err != nil {
		return werror.Wrap(err, "error marshalling root config")
	}
	if err := s.shims.WriteFile(rootConfigPath, rootData, 0644); err != nil {
		return werror.Wrap(err, "error writing root config")
	}

	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// validateRoot strictly decodes a v1alpha2 root file, rejecting a contexts key, unknown keys,
// wrong types, and an empty paths.base.
func (s *typedSource) validateRoot(rootPath string, fileData []byte, rootKeys map[string]any) error {
	if _, ok := rootKeys["contexts"]; ok {
		return werror.New(
			fmt.Sprintf("The v1alpha2 root file %s has the key %q. The root file cannot hold per-context values.", rootPath, "contexts"),
			"Run 'windsor migrate' to move the values into contexts/<name>/values.yaml.", nil)
	}
	if block, ok := rootKeys["paths"].(map[string]any); ok {
		if base, isText := block["base"].(string); isText && base == "" {
			return werror.New(
				fmt.Sprintf("The v1alpha2 root file %s sets paths.base to an empty value.", rootPath),
				"Set a relative directory, or remove the key.", nil)
		}
	}
	var root v1alpha2.Root
	if err := s.shims.YamlUnmarshalStrict(fileData, &root); err != nil {
		return werror.New(
			fmt.Sprintf("The v1alpha2 root file %s is invalid. The root file allows only version, environment, and paths.\n%s", rootPath, err),
			"Fix the key or value. Run 'windsor migrate' if the key comes from a v1alpha1 project.", err)
	}
	return nil
}

// rejectContextFiles fails if any context has a windsor.yaml or .yml. A v1alpha2 project never
// reads them, so their settings would silently stop applying.
func (s *typedSource) rejectContextFiles(rootPath, basePath string) error {
	contextsDir := filepath.Join(basePath, "contexts")
	entries, err := s.shims.ReadDir(contextsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return werror.Wrap(err, "error reading contexts directory")
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		for _, name := range []string{"windsor.yaml", "windsor.yml"} {
			path := filepath.Join(contextsDir, entry.Name(), name)
			if _, err := s.shims.Stat(path); err == nil {
				return werror.New(
					fmt.Sprintf("The context file %s exists beside the v1alpha2 root file %s. The CLI does not read it.", path, rootPath),
					"Run 'windsor migrate' to move its values into values.yaml.", nil)
			}
		}
	}
	return nil
}

// checkBaseSymlinks fails if base resolves outside the project root, checking the nearest existing
// parent if base doesn't exist yet. It passes if the root itself can't be resolved.
func (s *typedSource) checkBaseSymlinks(projectRoot, base string) error {
	root, err := s.shims.EvalSymlinks(projectRoot)
	if err != nil {
		return nil
	}
	tail := ""
	for current := base; ; {
		resolved, err := s.shims.EvalSymlinks(current)
		if err == nil {
			resolved = filepath.Join(resolved, tail)
			if rel, err := filepath.Rel(root, resolved); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("paths.base resolves through a symbolic link to %s, which is outside the project root", resolved)
			}
			return nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
		tail = filepath.Join(filepath.Base(current), tail)
		current = parent
	}
}

// =============================================================================
// Helpers
// =============================================================================

// validateBase rejects a base that is absolute, has a ".." element, is inside .windsor, or is the
// project root.
func validateBase(base string) error {
	slashed := strings.ReplaceAll(base, "\\", "/")
	if filepath.IsAbs(base) || strings.HasPrefix(slashed, "/") || (len(slashed) > 1 && slashed[1] == ':') {
		return fmt.Errorf("paths.base is %q, and the path MUST be relative", base)
	}
	for _, element := range strings.Split(slashed, "/") {
		if element == ".." {
			return fmt.Errorf("paths.base is %q, and the path MUST NOT contain '..'", base)
		}
	}
	cleaned := path.Clean(slashed)
	if cleaned == ".windsor" || strings.HasPrefix(cleaned, ".windsor/") {
		return fmt.Errorf("paths.base is %q, and the path MUST NOT be inside .windsor", base)
	}
	if cleaned == "." {
		return fmt.Errorf("paths.base resolves to the project root. Remove it, because the default already is the project root")
	}
	return nil
}

// convertV1alpha1 renames provider to platform in place. An existing non-empty platform wins.
func convertV1alpha1(values map[string]any) {
	provider, ok := values["provider"]
	if !ok {
		return
	}
	delete(values, "provider")
	if platform, _ := values["platform"].(string); platform == "" {
		values["platform"] = provider
	}
}
