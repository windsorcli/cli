// The file functions are the expression helpers that load content from files and template data.
// It provides file(), yaml(), and the file form of yamlString().
// Each function looks in the in-memory template data first, then reads the file system.
// A path must be relative, inside the template or project root, and outside each credential directory.

package evaluator

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// filePathRemediation is the hint for a file helper that cannot find or read its file.
const filePathRemediation = "Make sure that the file exists. A relative path resolves from the directory of the file that has the expression."

// fileScopeRemediation is the hint for a file helper that gets a path that it must not read.
const fileScopeRemediation = "Use a relative path to a file inside the template root or the project root. Do not use a file in a credential directory."

// credentialDirectories names the directories where Windsor and its tools keep the credentials of a context.
var credentialDirectories = []string{
	".aws", ".azure", ".gcp", ".kube", ".omni", ".talos", ".terraform", ".tfstate", ".vsphere",
}

// =============================================================================
// Public Methods
// =============================================================================

// CredentialDirectory returns the name of the credential directory that holds path, or "" when none does.
// It compares each part of path below a root in any letter case, and also by file identity from stat.
// A file system can accept more than one spelling of a name, and the identity finds each of them.
// It does not evaluate symlinks. The caller must pass the resolved path and roots to check a symlink target.
func CredentialDirectory(path string, roots []string, stat func(string) (os.FileInfo, error)) string {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err != nil || !isInsideAny(path, []string{root}) {
			continue
		}
		parent := root
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			current := filepath.Join(parent, part)
			for _, name := range credentialDirectories {
				if strings.EqualFold(part, name) || isSameFile(current, filepath.Join(parent, name), stat) {
					return name
				}
			}
			parent = current
		}
	}
	return ""
}

// =============================================================================
// Private Methods
// =============================================================================

// evaluateFileFunction returns the content of the file at pathArg as a string.
// It checks the path scope first, then looks in the template data, then reads the file system.
// It returns an error when the path is out of scope or the file cannot be read.
func (e *DefaultExpressionEvaluator) evaluateFileFunction(pathArg string, facetPath string) (any, error) {
	path := e.resolvePath(pathArg, facetPath)
	if err := e.checkFileScope("file", pathArg, path, facetPath); err != nil {
		return nil, err
	}

	content := e.lookupInTemplateData(pathArg, facetPath)
	if content == nil {
		var err error
		content, err = e.Shims.ReadFile(path)
		if err != nil {
			return nil, werror.New(fmt.Sprintf("The file() helper cannot read the file %s.", path), filePathRemediation, err)
		}
	}

	return string(content), nil
}

// evaluateYamlStringFromFile loads the file at pathArg, optionally templates it with input
// (scope = config + {"input": input}), and returns the result as a string without parsing YAML.
// Used by yamlString(path, input) for Terraform variables that expect a YAML string.
// Template expressions must use the input prefix, e.g. ${input.certSANs}, ${input.registryMirrors}.
// A pathArg that names no file is the content. An existing file that is out of scope is an error.
// A network path is also an error.
func (e *DefaultExpressionEvaluator) evaluateYamlStringFromFile(pathArg string, facetPath string, input any) (string, error) {
	var raw []byte
	path := e.resolvePath(pathArg, facetPath)
	if err := e.checkFileScope("yamlString", pathArg, path, facetPath); err != nil {
		if isNetworkPath(pathArg) || e.isFile(path) {
			return "", err
		}
	} else if raw = e.lookupInTemplateData(pathArg, facetPath); raw == nil {
		if content, err := e.Shims.ReadFile(path); err == nil {
			raw = content
		}
	}
	if raw == nil {
		raw = []byte(pathArg)
	}
	content := string(raw)
	if input != nil {
		config := e.getConfig()
		enrichedConfig := e.enrichConfig(config)
		scope := make(map[string]any)
		maps.Copy(scope, enrichedConfig)
		scope["input"] = input
		interpolated, err := e.evaluate(content, facetPath, scope, true)
		if err != nil {
			return "", werror.Wrap(err, "yamlString() failed to template")
		}
		str, ok := interpolated.(string)
		if !ok {
			return "", fmt.Errorf("yamlString(path, input) expects template to evaluate to a string, got %T", interpolated)
		}
		content = str
	}
	return content, nil
}

// evaluateYamlFunction parses YAML from a file path or from an inline YAML string.
// An argument that contains a newline is inline YAML, and the function reads no file.
// Otherwise it tries the template data and the filesystem, then parses the argument as YAML.
// When input is not nil, it templates the content with the context plus {"input": input}.
// It returns an error when the file or the YAML is not valid, or an existing file is out of scope.
func (e *DefaultExpressionEvaluator) evaluateYamlFunction(arg string, facetPath string, input any) (any, error) {
	var raw []byte
	if strings.Contains(arg, "\n") {
		raw = []byte(arg)
	} else {
		var err error
		raw, err = e.loadYamlSource(arg, facetPath)
		if err != nil {
			return nil, err
		}
		if raw == nil {
			if input == nil {
				var fallback any
				if err := e.Shims.YamlUnmarshal([]byte(arg), &fallback); err != nil {
					return nil, yamlFileNotFoundError(arg)
				}
				if _, ok := fallback.(string); ok {
					return nil, yamlFileNotFoundError(arg)
				}
				normalized := normalizeYamlResult(fallback)
				unwrapped := unwrapSingleElementList(normalized)
				if unwrapped != nil {
					return unwrapped, nil
				}
				return normalized, nil
			}
			return nil, yamlFileNotFoundError(arg)
		}
	}
	content := string(raw)
	if input != nil {
		config := e.getConfig()
		enrichedConfig := e.enrichConfig(config)
		scope := make(map[string]any)
		maps.Copy(scope, enrichedConfig)
		scope["input"] = input
		interpolated, err := e.evaluate(content, facetPath, scope, true)
		if err != nil {
			return nil, werror.Wrap(err, "yaml() failed to template")
		}
		str, ok := interpolated.(string)
		if !ok {
			return nil, fmt.Errorf("yaml() with input expects template to evaluate to a string, got %T", interpolated)
		}
		content = str
	}
	var value any
	if err := e.Shims.YamlUnmarshal([]byte(content), &value); err != nil {
		source := "its inline input"
		if !strings.Contains(arg, "\n") {
			source = arg
		}
		return nil, werror.New(fmt.Sprintf("The yaml() helper cannot parse the YAML in %s: %v", source, err),
			"Correct the YAML syntax at the line that the message shows.", err)
	}
	normalized := normalizeYamlResult(value)
	unwrapped := unwrapSingleElementList(normalized)
	if unwrapped != nil {
		return unwrapped, nil
	}
	return normalized, nil
}

// loadYamlSource returns the content of the file that arg names for yaml().
// With no facetPath, a "../" or "./" arg can also name a template data key under the template root.
// It returns nil content when arg names no file, and an error when arg names an out of scope file.
// It returns an error for a network path.
func (e *DefaultExpressionEvaluator) loadYamlSource(arg string, facetPath string) ([]byte, error) {
	path := e.resolvePath(arg, facetPath)
	var keyed []byte
	if facetPath == "" && (strings.HasPrefix(arg, "../") || strings.HasPrefix(arg, "./")) {
		key := filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(arg, "../"), "./"))
		if keyed = e.templateDataLookup(key); keyed != nil {
			arg, path = key, filepath.Join(e.templateRoot, key)
		}
	}
	if err := e.checkFileScope("yaml", arg, path, facetPath); err != nil {
		if isNetworkPath(arg) || e.isFile(path) {
			return nil, err
		}
		return nil, nil
	}
	if keyed != nil {
		return keyed, nil
	}
	if raw := e.lookupInTemplateData(arg, facetPath); raw != nil {
		return raw, nil
	}
	if facetPath == "" && e.templateRoot != "" && strings.HasPrefix(path, e.templateRoot) {
		if relPath, err := filepath.Rel(e.templateRoot, path); err == nil {
			if raw := e.templateDataLookup(filepath.ToSlash(relPath)); raw != nil {
				return raw, nil
			}
		}
	}
	content, err := e.Shims.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	return content, nil
}

// checkFileScope returns an error when pathArg is absolute, when path is not inside the template
// root or the project root, or when path is in a credential directory of any context.
// It checks path as written and again after symlink evaluation.
// A path that does not exist passes the second check, because there is no content to read.
func (e *DefaultExpressionEvaluator) checkFileScope(helper, pathArg, path, facetPath string) error {
	pathArg = strings.TrimSpace(pathArg)
	var roots []string
	for _, root := range []string{e.templateRoot, e.projectRoot} {
		if root != "" {
			roots = append(roots, filepath.Clean(root))
		}
	}
	refuse := func(reason string, cause error) error {
		source := ""
		if facetPath != "" {
			source = " in " + facetPath
		}
		return werror.New(fmt.Sprintf("The %s() helper%s cannot read %s, because %s. The allowed roots are %s.",
			helper, source, pathArg, reason, strings.Join(roots, " and ")), fileScopeRemediation, cause)
	}

	if filepath.IsAbs(pathArg) || filepath.VolumeName(pathArg) != "" || strings.HasPrefix(filepath.ToSlash(pathArg), "/") {
		return refuse("the path is absolute", nil)
	}
	if !isInsideAny(path, roots) {
		return refuse("it is outside the allowed roots", nil)
	}
	if name := CredentialDirectory(path, roots, e.Shims.Stat); name != "" {
		return refuse(fmt.Sprintf("it is in the credential directory %s", name), nil)
	}
	target, err := e.Shims.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return refuse("its symlinks cannot be evaluated", err)
	}
	targetRoots := make([]string, 0, len(roots))
	for _, root := range roots {
		if resolved, err := e.Shims.EvalSymlinks(root); err == nil {
			targetRoots = append(targetRoots, resolved)
		}
	}
	if !isInsideAny(target, targetRoots) {
		return refuse(fmt.Sprintf("it is a symlink to %s, outside the allowed roots", target), nil)
	}
	if name := CredentialDirectory(target, targetRoots, e.Shims.Stat); name != "" {
		return refuse(fmt.Sprintf("it is a symlink to %s, in the credential directory %s", target, name), nil)
	}
	return nil
}

// isFile reports whether path names an existing file that is not a directory.
func (e *DefaultExpressionEvaluator) isFile(path string) bool {
	info, err := e.Shims.Stat(path)
	return err == nil && !info.IsDir()
}

// templateDataLookup returns file content for the given key from templateData, trying both
// the key as-is and with a "_template/" prefix. The loader uses unprefixed keys (relative to
// template root); artifact bundles and tests may use "_template/"-prefixed keys.
func (e *DefaultExpressionEvaluator) templateDataLookup(key string) []byte {
	if e.templateData == nil || key == "" {
		return nil
	}
	if data := e.templateData[key]; data != nil {
		return data
	}
	return e.templateData["_template/"+key]
}

// lookupInTemplateData attempts to find file content in the template data map.
// It resolves the path argument relative to the facet file's directory, converting
// the facet path to a relative path from the template root if available. For paths
// that go up directories (../), it ensures the resolved path stays within the template
// root. Returns the file content if found, or nil if not present.
func (e *DefaultExpressionEvaluator) lookupInTemplateData(pathArg string, facetPath string) []byte {
	if e.templateData == nil {
		return nil
	}

	pathArg = strings.TrimSpace(pathArg)
	if filepath.IsAbs(pathArg) {
		return nil
	}

	if facetPath == "" {
		return nil
	}

	if e.templateRoot == "" {
		return nil
	}

	facetAbsPath := facetPath
	if !filepath.IsAbs(facetPath) {
		facetAbsPath = filepath.Join(e.templateRoot, facetPath)
	}

	facetDir := filepath.Dir(facetAbsPath)
	resolvedAbsPath := filepath.Clean(filepath.Join(facetDir, pathArg))

	if relPath, err := filepath.Rel(e.templateRoot, resolvedAbsPath); err == nil && !strings.HasPrefix(relPath, "..") {
		resolvedRelPath := strings.ReplaceAll(relPath, "\\", "/")
		if resolvedRelPath == "." {
			resolvedRelPath = ""
		}
		return e.templateDataLookup(resolvedRelPath)
	}

	return nil
}

// resolvePath returns path cleaned, and absolute when projectRoot or templateRoot is set.
// A relative path resolves from the directory of sourceFilePath, the file that holds the expression.
// A relative sourceFilePath resolves against templateRoot, and a result that is still relative
// resolves against projectRoot. When sourceFilePath is empty, path resolves against projectRoot,
// or else against templateRoot.
func (e *DefaultExpressionEvaluator) resolvePath(path string, sourceFilePath string) string {
	path = strings.TrimSpace(path)

	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}

	if sourceFilePath != "" {
		baseDir := sourceFilePath
		if !filepath.IsAbs(baseDir) && e.templateRoot != "" {
			baseDir = filepath.Join(e.templateRoot, baseDir)
		}
		baseDir = filepath.Dir(baseDir)
		result := filepath.Clean(filepath.Join(baseDir, path))
		if !filepath.IsAbs(result) && e.projectRoot != "" {
			result = filepath.Clean(filepath.Join(e.projectRoot, result))
		}
		return result
	}

	if e.projectRoot != "" {
		return filepath.Join(e.projectRoot, path)
	}
	return filepath.Join(e.templateRoot, path)
}

// =============================================================================
// Helpers
// =============================================================================

// isNetworkPath reports whether pathArg names a host, as a Windows UNC path does.
// The caller must not ask the file system about such a path, because Windows then contacts the host.
func isNetworkPath(pathArg string) bool {
	return strings.HasPrefix(filepath.ToSlash(strings.TrimSpace(pathArg)), "//")
}

// isSameFile reports whether both paths exist and stat finds that they are the same file or directory.
func isSameFile(first, second string, stat func(string) (os.FileInfo, error)) bool {
	firstInfo, err := stat(first)
	if err != nil {
		return false
	}
	secondInfo, err := stat(second)
	return err == nil && os.SameFile(firstInfo, secondInfo)
}

// isInsideAny reports whether path is one of roots or is below one of them.
func isInsideAny(path string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// yamlFileNotFoundError reports a yaml() argument that names no file and is not YAML content.
func yamlFileNotFoundError(arg string) error {
	return werror.New(fmt.Sprintf("The yaml() helper cannot find the file %s.", arg), filePathRemediation, nil)
}

// normalizeYamlResult converts YAML-unmarshaled values to map[string]any and []any so expr's
// Fetch uses map lookup for string keys instead of ToInt (slice index). Handles
// map[interface{}]interface{} and []interface{} from goccy/go-yaml.
func normalizeYamlResult(v any) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		out := make(map[string]any)
		iter := rv.MapRange()
		for iter.Next() {
			k := iter.Key()
			var key string
			switch k.Kind() {
			case reflect.Interface:
				if k.IsNil() {
					continue
				}
				key = fmt.Sprint(k.Elem().Interface())
			default:
				key = fmt.Sprint(k.Interface())
			}
			out[key] = normalizeYamlResult(iter.Value().Interface())
		}
		return out
	case reflect.Slice:
		if rv.Type().Elem().Kind() == reflect.String {
			return v
		}
		out := make([]any, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			elem := rv.Index(i)
			if elem.Kind() == reflect.Interface && !elem.IsNil() {
				elem = elem.Elem()
			}
			out = append(out, normalizeYamlResult(elem.Interface()))
		}
		return out
	default:
		return v
	}
}

// unwrapSingleElementList returns the single element when v is a list of one map-like value.
// expr's Fetch treats slice.key as slice[ToInt(key)], so .controlplane_labels on a list causes
// int(string) panic. Unwrapping allows yaml(path).key to work when the file has a single-document list at root.
// Uses reflection so any slice/map types from the YAML library (e.g. []interface{}, map[interface{}]interface{}) are accepted.
func unwrapSingleElementList(v any) any {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		return nil
	}
	if rv.Len() != 1 {
		return nil
	}
	first := rv.Index(0)
	if first.Kind() == reflect.Interface && !first.IsNil() {
		first = first.Elem()
	}
	if first.Kind() != reflect.Map {
		return nil
	}
	return first.Interface()
}
