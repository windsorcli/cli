// The file functions are the expression helpers that load content from files and template data.
// It provides file(), yaml(), and the file form of yamlString().
// Each function looks in the in-memory template data first, then reads the file system.
// A path must be relative, inside the template or project root, and allowed by RestrictedPath.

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
const fileScopeRemediation = "Use a relative path to a file inside the template root or the project root. Do not use a file in a credential directory or a context secret file."

// credentialDirectories names the directories where Windsor and its tools keep the credentials of a context.
var credentialDirectories = []string{
	".aws", ".azure", ".gcp", ".kube", ".omni", ".talos", ".terraform", ".tfstate", ".vsphere",
}

// contextSecretFiles names the plaintext secret files of a context, relative to contexts/<name>/.
var contextSecretFiles = []string{".env", "terraform/.env", "secrets.yaml", "secrets.yml"}

// =============================================================================
// Public Methods
// =============================================================================

// RestrictedPath describes the credential directory that holds path, or the context secret file that
// path names. It returns "" when path is neither. It compares each part of path below a root in any
// letter case, and also by file identity from stat. It does not evaluate symlinks. To check a symlink
// target, the caller must pass the resolved path and roots.
func RestrictedPath(path string, roots []string, stat func(string) (os.FileInfo, error)) string {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err != nil || !isInsideAny(path, []string{root}) {
			continue
		}
		parent := root
		parts := strings.Split(rel, string(filepath.Separator))
		for i, part := range parts {
			if name := matchName(parent, part, credentialDirectories, stat); name != "" {
				return "in the credential directory " + name
			}
			if name := contextSecretFile(parent, parts[i:], stat); name != "" {
				return "the context secret file " + name
			}
			parent = filepath.Join(parent, part)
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

	content, err := e.scopedTemplateData("file", pathArg, facetPath, e.templateDataKey(pathArg, facetPath))
	if err != nil {
		return nil, err
	}
	if content == nil {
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
// A pathArg that names no file is the content. A file or template data out of scope is an error.
// A network path is also an error. A template that includes itself with the same input is an error.
func (e *DefaultExpressionEvaluator) evaluateYamlStringFromFile(pathArg string, facetPath string, input any) (string, error) {
	var raw []byte
	path := e.resolvePath(pathArg, facetPath)
	key := e.templateDataKey(pathArg, facetPath)
	if err := e.checkFileScope("yamlString", pathArg, path, facetPath); err != nil {
		if e.namesFile(pathArg, path, key) {
			return "", err
		}
	} else if raw, err = e.scopedTemplateData("yamlString", pathArg, facetPath, key); err != nil {
		return "", err
	} else if raw == nil {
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
		child, err := e.enterResolution(fmt.Sprintf("template %q %#v", content, input), templateCycleError("yamlString"))
		if err != nil {
			return "", err
		}
		interpolated, err := child.evaluate(content, facetPath, scope, true)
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
// A template that includes itself with the same input is also an error.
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
		child, err := e.enterResolution(fmt.Sprintf("template %q %#v", content, input), templateCycleError("yaml"))
		if err != nil {
			return nil, err
		}
		interpolated, err := child.evaluate(content, facetPath, scope, true)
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
// It returns nil content when arg names no file. It returns an error for a network path, and when
// arg names a file or template data that is out of scope.
func (e *DefaultExpressionEvaluator) loadYamlSource(arg string, facetPath string) ([]byte, error) {
	path := e.resolvePath(arg, facetPath)
	key := e.templateDataKey(arg, facetPath)
	if facetPath == "" {
		trimmed := strings.TrimPrefix(strings.TrimPrefix(arg, "../"), "./")
		if slashed := filepath.ToSlash(trimmed); trimmed != arg && e.templateDataLookup(slashed) != nil {
			arg, path, key = slashed, filepath.Join(e.templateRoot, slashed), slashed
		} else if relPath, err := filepath.Rel(e.templateRoot, path); err == nil && e.templateRoot != "" {
			key = filepath.ToSlash(relPath)
		}
	}
	if err := e.checkFileScope("yaml", arg, path, facetPath); err != nil {
		if e.namesFile(arg, path, key) {
			return nil, err
		}
		return nil, nil
	}
	if raw, err := e.scopedTemplateData("yaml", arg, facetPath, key); raw != nil || err != nil {
		return raw, err
	}
	content, err := e.Shims.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	return content, nil
}

// checkFileScope returns an error when pathArg is absolute, when path is not inside the template
// root or the project root, or when RestrictedPath refuses path.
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
	if restriction := RestrictedPath(path, roots, e.Shims.Stat); restriction != "" {
		return refuse("it is "+restriction, nil)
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
	if restriction := RestrictedPath(target, targetRoots, e.Shims.Stat); restriction != "" {
		return refuse(fmt.Sprintf("it is a symlink to %s, %s", target, restriction), nil)
	}
	return nil
}

// namesFile reports whether a helper argument names a file, so that a refusal is an error.
// It is true for a network path, for a key with template data, and for an existing file at path.
// It does not ask the file system about a network path.
func (e *DefaultExpressionEvaluator) namesFile(pathArg, path, key string) bool {
	if isNetworkPath(pathArg) || e.templateDataLookup(key) != nil {
		return true
	}
	info, err := e.Shims.Stat(path)
	return err == nil && !info.IsDir()
}

// scopedTemplateData returns the template data for key, or nil when there is none.
// The loader follows symlinks, and the key that matches can differ from the path that the caller
// checked. It thus returns an error when checkFileScope refuses the path of the key that matches.
func (e *DefaultExpressionEvaluator) scopedTemplateData(helper, pathArg, facetPath, key string) ([]byte, error) {
	match := e.matchTemplateDataKey(key)
	if match == "" {
		return nil, nil
	}
	if err := e.checkFileScope(helper, pathArg, filepath.Join(e.templateRoot, match), facetPath); err != nil {
		return nil, err
	}
	return e.templateData[match], nil
}

// templateDataLookup returns the template data for key, or nil when there is none.
func (e *DefaultExpressionEvaluator) templateDataLookup(key string) []byte {
	if match := e.matchTemplateDataKey(key); match != "" {
		return e.templateData[match]
	}
	return nil
}

// matchTemplateDataKey returns key, or key with a "_template/" prefix, when the template data has it.
// The loader uses keys relative to the template root, and an artifact bundle can use the prefix.
// It returns "" when neither key has content.
func (e *DefaultExpressionEvaluator) matchTemplateDataKey(key string) string {
	if key == "" {
		return ""
	}
	for _, candidate := range []string{key, "_template/" + key} {
		if e.templateData[candidate] != nil {
			return candidate
		}
	}
	return ""
}

// templateDataKey returns the template data key that pathArg names from the directory of facetPath.
// A relative facetPath resolves against the template root. It returns "" when pathArg is absolute,
// when facetPath or the template root is empty, or when the result is outside the template root.
func (e *DefaultExpressionEvaluator) templateDataKey(pathArg string, facetPath string) string {
	pathArg = strings.TrimSpace(pathArg)
	if filepath.IsAbs(pathArg) || facetPath == "" || e.templateRoot == "" {
		return ""
	}
	facetAbsPath := facetPath
	if !filepath.IsAbs(facetPath) {
		facetAbsPath = filepath.Join(e.templateRoot, facetPath)
	}
	relPath, err := filepath.Rel(e.templateRoot, filepath.Join(filepath.Dir(facetAbsPath), pathArg))
	if err != nil || relPath == "." || strings.HasPrefix(relPath, "..") {
		return ""
	}
	return strings.ReplaceAll(relPath, "\\", "/")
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

// contextSecretFile returns the context secret file that parts name, or "" when they name none.
// The first of parts is a name in parent, and it must be the contexts directory.
// A context name can contain a slash, so the rule applies at any depth below that directory.
// The _template directory holds a blueprint and is not a context.
func contextSecretFile(parent string, parts []string, stat func(string) (os.FileInfo, error)) string {
	if len(parts) < 3 || parts[1] == "_template" || matchName(parent, parts[0], []string{"contexts"}, stat) == "" {
		return ""
	}
	for i := 2; i < len(parts); i++ {
		contextRoot := filepath.Join(parent, filepath.Join(parts[:i]...))
		if name := matchName(contextRoot, filepath.Join(parts[i:]...), contextSecretFiles, stat); name != "" {
			return name
		}
	}
	return ""
}

// matchName returns the entry of names that rel, a path below parent, refers to, or "" for no match.
// It compares in any letter case, and also by file identity from stat.
func matchName(parent, rel string, names []string, stat func(string) (os.FileInfo, error)) string {
	for _, name := range names {
		local := filepath.FromSlash(name)
		if strings.EqualFold(rel, local) || isSameFile(filepath.Join(parent, rel), filepath.Join(parent, local), stat) {
			return name
		}
	}
	return ""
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

// templateCycleError reports a template that includes itself with the same input.
func templateCycleError(helper string) error {
	return werror.New(fmt.Sprintf("The %s() helper cannot template its input, because the template includes itself.", helper),
		"Remove the reference from the template to itself.", nil)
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
