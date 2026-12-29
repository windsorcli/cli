// The check for remote references in an artifact
// Kustomize clones or downloads each remote reference of a kustomization, with commands and requests that
// the artifact controls. windsor refuses the file before kustomize reads the reference.

package directory

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"sigs.k8s.io/kustomize/api/konfig"
	"sigs.k8s.io/kustomize/api/provider"
	"sigs.k8s.io/kustomize/api/resmap"
	"sigs.k8s.io/kustomize/api/types"
	"sigs.k8s.io/kustomize/kyaml/filesys"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// remoteReference matches each text that kustomize can read as a repository or a URL.
var remoteReference = regexp.MustCompile(
	`(?i)^\s*(git::|https?:|[a-z][a-z0-9+.-]*://|[a-z0-9][a-z0-9._-]*@.*[:/]|github\.com[:/])`,
)

// referenceKeys are the fields, in lower case, whose text kustomize reads as a path.
var referenceKeys = []string{
	"additionalvaluesfiles", "bases", "components", "configurations", "crds", "env", "envs", "files",
	"generators", "patchesstrategicmerge", "path", "paths", "resources", "transformers", "validators",
	"valuesfile",
}

// =============================================================================
// Types
// =============================================================================

// localFiles is a file system that refuses a kustomization with a remote reference. Kustomize ignores a
// kustomization that it cannot read, so refused keeps the first error.
type localFiles struct {
	filesys.FileSystem
	refused error
}

// =============================================================================
// Public Methods
// =============================================================================

// ReadFile reads a file, and checks it when it is a kustomization.
func (f *localFiles) ReadFile(path string) ([]byte, error) {
	content, err := f.FileSystem.ReadFile(path)
	if err != nil || !slices.Contains(konfig.RecognizedKustomizationFileNames(), filepath.Base(path)) {
		return content, err
	}
	if err := f.checkKustomization(filepath.Dir(path), content); err != nil {
		if f.refused == nil {
			f.refused = err
		}
		return nil, err
	}
	return content, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// checkKustomization refuses a kustomization with a remote reference. It decodes the file with the
// functions of kustomize, so a field that kustomize accepts cannot pass without the check.
func (f *localFiles) checkKustomization(dir string, content []byte) error {
	var kustomization types.Kustomization
	if err := kustomization.Unmarshal(content); err != nil {
		return err
	}
	data, err := json.Marshal(kustomization)
	if err != nil {
		return err
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if err := checkReferences(fields); err != nil {
		return err
	}
	for _, plugins := range [][]string{
		kustomization.Generators, kustomization.Transformers, kustomization.Validators,
	} {
		for _, plugin := range plugins {
			if err := f.checkPlugin(dir, plugin); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkPlugin refuses the configuration of a generator, a transformer, or a validator when it has a
// remote reference. It refuses a directory, because a build of that directory can make the reference.
func (f *localFiles) checkPlugin(dir, plugin string) error {
	factory := resmap.NewFactory(provider.NewDefaultDepProvider().GetResourceFactory())
	resources, err := factory.NewResMapFromBytes([]byte(plugin))
	if err != nil {
		path := plugin
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if f.IsDir(path) {
			return werror.Errorf("windsor does not build a kustomization whose plugin configuration is a directory")
		}
		content, err := f.FileSystem.ReadFile(path)
		if err != nil {
			return err
		}
		if resources, err = factory.NewResMapFromBytes(content); err != nil {
			return err
		}
	}
	for _, resource := range resources.Resources() {
		fields, err := resource.Map()
		if err != nil {
			return err
		}
		if err := checkReferences(fields); err != nil {
			return err
		}
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// checkReferences refuses a remote reference in each field that holds a path, at each depth.
func checkReferences(value any) error {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range sortedKeys(typed) {
			if slices.Contains(referenceKeys, strings.ToLower(key)) && hasRemote(typed[key]) {
				return werror.Errorf(
					"the field %s of a kustomization in the artifact has a remote reference, and windsor builds only local files",
					key,
				)
			}
			if err := checkReferences(typed[key]); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range typed {
			if err := checkReferences(item); err != nil {
				return err
			}
		}
	}
	return nil
}

// hasRemote reports whether a text, or an item of a list, is a remote reference. A generator can put a
// key and an equals sign before the path.
func hasRemote(value any) bool {
	switch typed := value.(type) {
	case string:
		_, path, _ := strings.Cut(typed, "=")
		return remoteReference.MatchString(typed) || remoteReference.MatchString(path)
	case []any:
		return slices.ContainsFunc(typed, hasRemote)
	}
	return false
}
