// The processor_configmaps file holds the ConfigMap collection step of the BlueprintProcessor.
// It provides the evaluation of the configMaps: entries of a flux system in a facet.
// It expands each files: pattern in the template root or the project root, and reads the matches.
// It checks the patterns, the matched files, and the keys before anything reaches a cluster.
// ProjectFileWarnings names the project files that a local facet reads but a bundle does not include.

package blueprint

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Constants
// =============================================================================

// configMapKeyPattern is the set of names that Kubernetes accepts as a ConfigMap data key.
var configMapKeyPattern = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)

// =============================================================================
// Types
// =============================================================================

// configMapFile is one file that a files: pattern matched.
type configMapFile struct {
	key       string
	path      string
	blueprint bool
}

// =============================================================================
// Public Methods
// =============================================================================

// ProjectFileWarnings returns one warning for each project-root pattern of a local template facet that
// matched files. The bundle does not include project-root files, so a consumer of the blueprint does
// not get them. The warnings follow the flux system order, then the ConfigMap name and the pattern.
func ProjectFileWarnings(bp *blueprintv1alpha1.Blueprint) []string {
	if bp == nil {
		return nil
	}
	var warnings []string
	for _, system := range bp.FluxSystems {
		for _, name := range slices.Sorted(maps.Keys(system.ConfigMaps)) {
			files := system.ConfigMaps[name].ProjectFiles
			for _, pattern := range slices.Sorted(maps.Keys(files)) {
				warnings = append(warnings, fmt.Sprintf(
					"ConfigMap %q of flux system %q has the project-root pattern %q, which matches %s. The bundle does not include these files. Move them under contexts/_template and start the pattern with ./.",
					name, system.Name, pattern, strings.Join(files[pattern], ", ")))
			}
		}
	}
	return warnings
}

// =============================================================================
// Private Methods
// =============================================================================

// collectSystemConfigMaps evaluates each configMaps: entry of system in place. It evaluates data with
// the facet scope, marks each deferred data key, and reads the files: matches into FileData. Each
// error names the ConfigMap and the flux system.
func (p *BaseBlueprintProcessor) collectSystemConfigMaps(facet blueprintv1alpha1.Facet, system *blueprintv1alpha1.FluxSystem, scope map[string]any) error {
	if len(system.ConfigMaps) == 0 {
		return nil
	}
	out := make(map[string]blueprintv1alpha1.ConfigMapEntry, len(system.ConfigMaps))
	for name, entry := range system.ConfigMaps {
		evaluated, err := p.collectConfigMap(facet, system.Name, name, entry, scope)
		if err != nil {
			return werror.Wrap(err, "configMap %q in flux system %q", name, system.Name)
		}
		out[name] = evaluated
	}
	system.ConfigMaps = out
	return nil
}

// collectConfigMap returns entry with its data evaluated and its files read into FileData. A later
// pattern replaces the keys of an earlier pattern. Two matches of one pattern with the same key are an
// error. When input is set, it templates each template-root file with the scope plus input. It records
// the project-root matches of a local template facet in ProjectFiles.
func (p *BaseBlueprintProcessor) collectConfigMap(facet blueprintv1alpha1.Facet, systemName, name string, entry blueprintv1alpha1.ConfigMapEntry, scope map[string]any) (blueprintv1alpha1.ConfigMapEntry, error) {
	result := entry.DeepCopy()
	if len(entry.Data) > 0 {
		for key := range entry.Data {
			if !configMapKeyPattern.MatchString(key) {
				return result, configMapKeyError(key, "data key")
			}
		}
		data, deferredKeys, err := p.evaluateSubstitutions(entry.Data, facet.Path, scope)
		if err != nil {
			return result, err
		}
		result.Data = data
		for key := range deferredKeys {
			p.markDeferredPath(fluxConfigMapDataPrefix(systemName, name) + key)
		}
	}

	var fileScope map[string]any
	if entry.Input != "" {
		input, err := p.evaluator.Evaluate(entry.Input, facet.Path, scope, true)
		if err != nil {
			return result, werror.Wrap(err, "failed to evaluate input")
		}
		fileScope = make(map[string]any, len(scope)+1)
		maps.Copy(fileScope, scope)
		fileScope["input"] = input
	}

	patterns, err := p.evaluateStringSlice(entry.Files, facet.Path, scope)
	if err != nil {
		return result, werror.Wrap(err, "failed to evaluate files")
	}
	fileData := make(map[string]string)
	var projectFiles map[string][]string
	for _, pattern := range patterns {
		matches, err := p.expandConfigMapPattern(facet, pattern)
		if err != nil {
			return result, err
		}
		if rels := p.localProjectFiles(facet, matches); len(rels) > 0 {
			if projectFiles == nil {
				projectFiles = make(map[string][]string)
			}
			projectFiles[pattern] = rels
		}
		seen := make(map[string]string, len(matches))
		for _, match := range matches {
			if previous, ok := seen[match.key]; ok {
				return result, werror.New(fmt.Sprintf("files pattern %q matches %s and %s, which have the same key %q", pattern, previous, match.path, match.key),
					"Change the pattern so that it matches one file for each name.", nil)
			}
			seen[match.key] = match.path
			content, err := p.readConfigMapFile(match, facet.Path, fileScope)
			if err != nil {
				return result, err
			}
			fileData[match.key] = content
		}
	}
	result.FileData = nil
	if len(fileData) > 0 {
		result.FileData = fileData
	}
	result.ProjectFiles = projectFiles
	return result, nil
}

// localProjectFiles returns the project-relative paths of the project-root matches, in slash form.
// It returns nil when the facet is not in the template root of the project.
func (p *BaseBlueprintProcessor) localProjectFiles(facet blueprintv1alpha1.Facet, matches []configMapFile) []string {
	if p.runtime == nil || p.runtime.TemplateRoot == "" || facet.Root == "" ||
		filepath.Clean(facet.Root) != filepath.Clean(p.runtime.TemplateRoot) {
		return nil
	}
	var rels []string
	for _, match := range matches {
		if match.blueprint {
			continue
		}
		rel, err := filepath.Rel(p.runtime.ProjectRoot, match.path)
		if err != nil {
			continue
		}
		rels = append(rels, filepath.ToSlash(rel))
	}
	return rels
}

// expandConfigMapPattern returns the files that pattern matches, in glob order. A pattern that starts
// with ./ or ../ resolves from the folder of the facet file in the template root. Any other pattern
// resolves in the project root. It skips directories, dot files, and matches under a dot folder or
// contexts/, in any case. A match that is a broken symlink, is not a regular file, or is larger than
// configMapMaxBytes is an error. A match that checkConfigMapMatch refuses is also an error.
func (p *BaseBlueprintProcessor) expandConfigMapPattern(facet blueprintv1alpha1.Facet, pattern string) ([]configMapFile, error) {
	projectRoot := ""
	if p.runtime != nil {
		projectRoot = p.runtime.ProjectRoot
	}
	glob, root, blueprint, err := resolveConfigMapPattern(pattern, facet.Path, facet.Root, projectRoot)
	if err != nil || glob == "" {
		return nil, err
	}
	paths, err := p.shims.Glob(glob)
	if err != nil {
		return nil, werror.Wrap(err, "files pattern %q is not valid", pattern)
	}
	var files []configMapFile
	for _, path := range paths {
		rel, err := filepath.Rel(root, path)
		if err != nil || skipConfigMapMatch(rel, blueprint) {
			continue
		}
		info, err := p.shims.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, werror.New(fmt.Sprintf("file %s is a symlink to a file that does not exist", path),
				"Remove the symlink, or point it at a file inside the folder.", nil)
		}
		if err != nil {
			return nil, werror.Wrap(err, "failed to read file %s", path)
		}
		if info.IsDir() {
			continue
		}
		if !info.Mode().IsRegular() {
			return nil, werror.New(fmt.Sprintf("file %s is not a regular file", path),
				"Remove the file from the folder, or change the pattern so that it does not match the file.", nil)
		}
		if info.Size() > configMapMaxBytes {
			return nil, werror.New(fmt.Sprintf("file %s is %d bytes, which is larger than the ConfigMap limit of %d bytes", path, info.Size(), configMapMaxBytes),
				"Remove the file from the folder, or change the pattern so that it does not match the file.", nil)
		}
		if err := p.checkConfigMapMatch(path, root); err != nil {
			return nil, err
		}
		key := filepath.Base(path)
		if !configMapKeyPattern.MatchString(key) {
			return nil, configMapKeyError(key, "file "+path)
		}
		files = append(files, configMapFile{key: key, path: path, blueprint: blueprint})
	}
	return files, nil
}

// checkConfigMapMatch returns an error when path is a credential or a secret file of any context, or
// when it is a symlink to one. It also returns an error when path resolves to a place outside root.
// It compares the resolved path with the resolved root.
func (p *BaseBlueprintProcessor) checkConfigMapMatch(path, root string) error {
	if restriction := evaluator.RestrictedPath(path, []string{root}, p.shims.Stat); restriction != "" {
		return werror.New(fmt.Sprintf("file %s is %s", path, restriction),
			"Change the pattern so that it does not match the file.", nil)
	}
	target, err := p.shims.EvalSymlinks(path)
	if err != nil {
		return werror.Wrap(err, "failed to resolve file %s", path)
	}
	resolvedRoot, err := p.shims.EvalSymlinks(root)
	if err != nil {
		resolvedRoot = root
	}
	if !isPathInside(target, resolvedRoot) {
		return werror.New(fmt.Sprintf("file %s is a symlink to %s, which is outside %s", path, target, root),
			"Copy the file into the folder, or point the symlink at a file inside the folder.", nil)
	}
	if restriction := evaluator.RestrictedPath(target, []string{resolvedRoot}, p.shims.Stat); restriction != "" {
		return werror.New(fmt.Sprintf("file %s is a symlink to %s, which is %s", path, target, restriction),
			"Remove the symlink, or change the pattern so that it does not match the symlink.", nil)
	}
	return nil
}

// readConfigMapFile returns the content of match. The content must be valid UTF-8. When scope is not
// nil and match is a template-root file, it templates the content with scope, and the result must be
// a string. It never templates a project-root file.
func (p *BaseBlueprintProcessor) readConfigMapFile(match configMapFile, facetPath string, scope map[string]any) (string, error) {
	raw, err := p.shims.ReadFile(match.path)
	if err != nil {
		return "", werror.Wrap(err, "failed to read file %s", match.path)
	}
	if !utf8.Valid(raw) {
		return "", werror.New(fmt.Sprintf("file %s is not valid UTF-8 text", match.path),
			"Remove the file from the folder, or change the pattern so that it does not match the file.", nil)
	}
	if scope == nil || !match.blueprint {
		return string(raw), nil
	}
	templated, err := p.evaluator.Evaluate(string(raw), facetPath, scope, true)
	if err != nil {
		return "", werror.Wrap(err, "failed to template file %s", match.path)
	}
	str, ok := templated.(string)
	if !ok {
		return "", fmt.Errorf("file %s must template to a string, got %T", match.path, templated)
	}
	return str, nil
}

// =============================================================================
// Helpers
// =============================================================================

// resolveConfigMapPattern returns the absolute glob of pattern, its root, and whether the root is the
// template root. An empty pattern returns an empty glob. It refuses an absolute pattern and a ** segment.
// A template-root pattern must stay inside templateRoot. A project-root pattern must not have a ..
// segment, a dot segment, or a contexts/ start in any case.
func resolveConfigMapPattern(pattern, facetPath, templateRoot, projectRoot string) (string, string, bool, error) {
	if pattern == "" {
		return "", "", false, nil
	}
	slashed := filepath.ToSlash(pattern)
	if filepath.IsAbs(pattern) || filepath.VolumeName(pattern) != "" || strings.HasPrefix(slashed, "/") {
		return "", "", false, configMapPatternError(pattern, "is absolute", "Use a path relative to the project root, or start the path with ./ for a blueprint file.")
	}
	if strings.Contains(slashed, "**") {
		return "", "", false, configMapPatternError(pattern, "contains **", "Use one * for each folder level. Files in subfolders are not supported.")
	}
	if strings.HasPrefix(slashed, "./") || strings.HasPrefix(slashed, "../") {
		if templateRoot == "" || facetPath == "" {
			return "", "", false, configMapPatternError(pattern, "starts with ./ or ../, but the facet has no template root", "Put the facet in the facets folder of a blueprint, or use a project-root path.")
		}
		glob := filepath.Join(filepath.Dir(facetPath), filepath.FromSlash(slashed))
		if !isPathInside(glob, templateRoot) {
			return "", "", false, configMapPatternError(pattern, "resolves outside the template root", "Keep the path inside the contexts/_template folder of the blueprint.")
		}
		return glob, templateRoot, true, nil
	}
	segments := strings.Split(slashed, "/")
	if hasDotSegment(segments) {
		return "", "", false, configMapPatternError(pattern, "has a segment that starts with a dot", "Remove the . and .. segments, and do not read from a dot folder.")
	}
	if strings.EqualFold(segments[0], "contexts") {
		return "", "", false, configMapPatternError(pattern, "starts under contexts/", "Move the files out of contexts/, or start the path with ./ for a blueprint file.")
	}
	if projectRoot == "" {
		return "", "", false, configMapPatternError(pattern, "needs a project root, but none is set", "Run the command in a Windsor project.")
	}
	return filepath.Join(projectRoot, filepath.FromSlash(slashed)), projectRoot, false, nil
}

// skipConfigMapMatch reports whether a match at rel, relative to its root, is out of the pattern
// results. It skips a dot file, a match under a dot folder, and a project-root match under contexts/ in
// any case.
func skipConfigMapMatch(rel string, blueprint bool) bool {
	segments := strings.Split(filepath.ToSlash(rel), "/")
	if !blueprint && strings.EqualFold(segments[0], "contexts") {
		return true
	}
	return hasDotSegment(segments)
}

// hasDotSegment reports whether a path segment starts with a dot.
func hasDotSegment(segments []string) bool {
	return slices.ContainsFunc(segments, func(segment string) bool {
		return strings.HasPrefix(segment, ".")
	})
}

// isPathInside reports whether path is root or a path under root, after both are cleaned.
func isPathInside(path, root string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// fluxConfigMapDataPrefix returns the composed-path prefix of the data keys of a flux system ConfigMap.
func fluxConfigMapDataPrefix(system, name string) string {
	return "flux." + system + ".configmaps." + name + "."
}

// configMapPatternError returns the error for a files: pattern that breaks a rule.
func configMapPatternError(pattern, reason, hint string) error {
	return werror.New(fmt.Sprintf("files pattern %q %s", pattern, reason), hint, nil)
}

// configMapKeyError returns the error for a key that Kubernetes does not accept.
func configMapKeyError(key, where string) error {
	return werror.New(fmt.Sprintf("key %q of %s has a character that a ConfigMap key cannot have", key, where),
		"Rename the key or the file. A key can have only letters, digits, -, _, and .", nil)
}
