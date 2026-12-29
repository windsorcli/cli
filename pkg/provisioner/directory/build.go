// The build of a Kustomization
// It builds an extracted artifact in the same way as Flux, and returns the names of the built objects.

package directory

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	securejoin "github.com/cyphar/filepath-securejoin"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/kustomize"
	securefs "github.com/fluxcd/pkg/kustomize/filesys"
	"github.com/fluxcd/pkg/sourceignore"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/kustomize/api/resmap"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
)

// =============================================================================
// Private Methods
// =============================================================================

// variables returns the substitutions of a Kustomization. A later ConfigMap replaces the value of an
// earlier one, and an inline value replaces both.
func (r *request) variables(flux *kustomizev1.Kustomization) map[string]string {
	values := map[string]string{}
	if flux.Spec.PostBuild == nil {
		return values
	}
	sets := r.fluxConfigMaps()
	for _, reference := range flux.Spec.PostBuild.SubstituteFrom {
		maps.Copy(values, sets[reference.Name])
	}
	maps.Copy(values, flux.Spec.PostBuild.Substitute)
	return values
}

// =============================================================================
// Helpers
// =============================================================================

// removeIgnored deletes the files that Flux leaves out of an artifact.
func removeIgnored(dir string) error {
	domain := strings.Split(dir, string(filepath.Separator))
	patterns, err := sourceignore.LoadIgnorePatterns(dir, domain)
	if err != nil {
		return err
	}
	matcher := sourceignore.NewDefaultMatcher(patterns, domain)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if matcher.Match(append(slices.Clone(domain), strings.Split(path, "/")...), false) {
			return root.Remove(path)
		}
		return nil
	})
}

// buildObjects builds a Kustomization from an extracted artifact, and returns its objects. It puts back
// each file that it changes, so another Kustomization can use the same path.
func buildObjects(
	ctx context.Context,
	root string,
	flux *kustomizev1.Kustomization,
	variables map[string]string,
) (built []kubernetes.InventoryEntry, err error) {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(flux)
	if err != nil {
		return nil, err
	}
	object := unstructured.Unstructured{Object: content}
	path, err := securejoin.SecureJoin(root, flux.Spec.Path)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return nil, werror.Errorf("the artifact does not have the directory %s", flux.Spec.Path)
	}

	action, err := kustomize.NewGenerator(root, object).WriteFile(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cleanErr := kustomize.CleanDirectory(path, action); err == nil && cleanErr != nil {
			err = cleanErr
		}
	}()
	resources, err := buildLocal(root, path)
	if err != nil {
		return nil, err
	}
	if flux.Spec.PostBuild != nil {
		if err := substitute(ctx, resources, object, variables); err != nil {
			return nil, err
		}
	}
	for _, resource := range resources.Resources() {
		id := resource.CurId()
		built = append(
			built,
			kubernetes.InventoryEntry{
				Group:     id.Group,
				Kind:      id.Kind,
				Namespace: resource.GetNamespace(),
				Name:      resource.GetName(),
			},
		)
	}
	return built, nil
}

// buildLocal builds a directory with kustomize, and refuses each remote reference before kustomize uses it.
func buildLocal(root, path string) (resmap.ResMap, error) {
	disk, err := securefs.MakeFsOnDiskSecure(root)
	if err != nil {
		return nil, err
	}
	files := &localFiles{FileSystem: disk}
	resources, err := kustomize.Build(files, path)
	if files.refused != nil {
		return nil, files.refused
	}
	return resources, err
}

// substitute replaces the variables in each built object. It gives the variables inline, so it reads
// nothing from the cluster.
func substitute(
	ctx context.Context,
	resources resmap.ResMap,
	object unstructured.Unstructured,
	variables map[string]string,
) error {
	inline := make(map[string]any, len(variables))
	for name, value := range variables {
		inline[name] = value
	}
	object = *object.DeepCopy()
	if err := unstructured.SetNestedMap(
		object.Object,
		map[string]any{"substitute": inline},
		"spec",
		"postBuild",
	); err != nil {
		return err
	}
	for _, resource := range resources.Resources() {
		replaced, err := kustomize.SubstituteVariables(ctx, nil, object, resource, kustomize.SubstituteWithDryRun(true))
		if err != nil {
			return werror.Errorf("the substitution in %s %s failed: %w", resource.GetKind(), resource.GetName(), err)
		}
		if replaced == nil {
			continue
		}
		if _, err := resources.Replace(replaced); err != nil {
			return err
		}
	}
	return nil
}
