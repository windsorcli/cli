// Loading content for file(), yaml() and yamlString(path, input), from in-memory template data first and
// then disk. Paths must be relative, stay inside the template or project root, and not point at credentials
// or secret files.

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

// filePathRemediation is the hint for a file that can't be found or read.
const filePathRemediation = "Make sure that the file exists. A relative path resolves from the directory of the file that has the expression."

// fileScopeRemediation is the hint for a path the helpers refuse to read.
const fileScopeRemediation = "Use a relative path to a file inside the template root or the project root. Do not use a file in a credential directory or a context secret file."

// credentialDirectories are where Windsor and its tools keep a context's credentials.
var credentialDirectories = []string{
	".aws", ".azure", ".gcp", ".kube", ".omni", ".talos", ".terraform", ".tfstate", ".vsphere",
}

// contextSecretFiles are the plaintext secret files of a context, relative to contexts/<name>/.
var contextSecretFiles = []string{".env", "terraform/.env", "secrets.yaml", "secrets.yml"}

// =============================================================================
// Public Methods
// =============================================================================

// RestrictedPath says why path is off limits (a credential directory or context secret file under a root),
// or returns "". It matches in any letter case and by file identity. Symlinks aren't followed, so pass
// resolved paths to check a target.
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

// evaluateFileFunction returns the content for file(pathArg). The scope check runs before anything is read,
// and template data wins over disk.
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

// evaluateYamlStringFromFile returns the text of pathArg, templated with input when it's not nil. If pathArg
// names no readable file, pathArg itself is the content. An out-of-scope file, a network path or a
// self-including template is an error.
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

// evaluateYamlFunction parses YAML for yaml(). An arg with a newline is inline content, otherwise a file,
// and a missing file is parsed as YAML only without input. With input the content is templated first. A lone
// one-map list is unwrapped.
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

// loadYamlSource returns the file content that arg names for yaml(), or nil when it names none or the read
// fails. Without a facetPath, "../x" or "./x" can also match template data. An out-of-scope file is an
// error.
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

// checkFileScope refuses absolute paths, paths outside the template and project roots, and RestrictedPath
// hits. It checks the path as written and again with symlinks resolved. A path that doesn't exist passes the
// second check.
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

// namesFile reports whether a helper argument refers to a file, so a scope refusal must be an error and not
// a fallback to inline content. A network path counts without touching the file system.
func (e *DefaultExpressionEvaluator) namesFile(pathArg, path, key string) bool {
	if isNetworkPath(pathArg) || e.templateDataLookup(key) != nil {
		return true
	}
	info, err := e.Shims.Stat(path)
	return err == nil && !info.IsDir()
}

// scopedTemplateData returns the template data for key, or nil. It re-checks scope on the key that actually
// matched, which can differ from the path the caller checked.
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

// templateDataLookup returns the template data for key, or nil. It doesn't check scope.
func (e *DefaultExpressionEvaluator) templateDataLookup(key string) []byte {
	if match := e.matchTemplateDataKey(key); match != "" {
		return e.templateData[match]
	}
	return nil
}

// matchTemplateDataKey returns key, or "_template/"+key, whichever has template data, or "". Bundles can use
// either form.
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

// templateDataKey turns pathArg, relative to the directory of facetPath, into a template data key. It
// returns "" for an absolute path, an empty facetPath or template root, or a result outside the template
// root.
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

// resolvePath resolves a relative path from the directory of the file holding the expression, itself
// relative to templateRoot, then projectRoot. With no source file, projectRoot is tried before templateRoot.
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

// isNetworkPath reports whether pathArg names a host, like a Windows UNC path. Don't stat such a path,
// because Windows then contacts the host.
func isNetworkPath(pathArg string) bool {
	return strings.HasPrefix(filepath.ToSlash(strings.TrimSpace(pathArg)), "//")
}

// contextSecretFile returns the secret file that parts name below a contexts directory, or "". Context names
// can contain slashes, so any depth matches. The _template directory isn't a context.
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

// matchName returns the entry of names that rel (below parent) refers to, or "". It matches in any letter
// case and by file identity.
func matchName(parent, rel string, names []string, stat func(string) (os.FileInfo, error)) string {
	for _, name := range names {
		local := filepath.FromSlash(name)
		if strings.EqualFold(rel, local) || isSameFile(filepath.Join(parent, rel), filepath.Join(parent, local), stat) {
			return name
		}
	}
	return ""
}

// isSameFile reports whether both paths exist and are the same file or directory.
func isSameFile(first, second string, stat func(string) (os.FileInfo, error)) bool {
	firstInfo, err := stat(first)
	if err != nil {
		return false
	}
	secondInfo, err := stat(second)
	return err == nil && os.SameFile(firstInfo, secondInfo)
}

// isInsideAny reports whether path is one of roots or below one.
func isInsideAny(path string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// templateCycleError is returned when a template includes itself with the same input.
func templateCycleError(helper string) error {
	return werror.New(fmt.Sprintf("The %s() helper cannot template its input, because the template includes itself.", helper),
		"Remove the reference from the template to itself.", nil)
}

// yamlFileNotFoundError is returned when a yaml() argument names no file and isn't usable as YAML content.
func yamlFileNotFoundError(arg string) error {
	return werror.New(fmt.Sprintf("The yaml() helper cannot find the file %s.", arg), filePathRemediation, nil)
}

// normalizeYamlResult converts decoded maps and slices to map[string]any and []any, because expr treats
// other map types as index lookups. Nil keys are dropped, and string slices are left as is.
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

// unwrapSingleElementList returns the map inside a one-element list, or nil. Without this, yaml(path).key
// panics in expr on a file whose root is such a list.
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
