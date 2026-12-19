// The handler_loading file holds the source loading steps of the BlueprintHandler.
// It provides loading of init blueprints, the user blueprint, the local template, and sources.
// It loads nested sources until no new source appears, and orders loaders by dependency.
// A source that fails to load, the local template included, returns an error.

package blueprint

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/artifact"
)

// =============================================================================
// Private Methods
// =============================================================================

// getMergedTemplateData returns template file contents from all loaded blueprint sources merged
// into a single map. Used by the evaluator when resolving yaml() and similar file-based
// expressions so OCI-loaded blueprints resolve from in-memory template data. When no loaders
// have template data, falls back to loading from the runtime template root.
func (h *BaseBlueprintHandler) getMergedTemplateData() map[string][]byte {
	merged := make(map[string][]byte)
	for _, loader := range h.sourceBlueprintLoaders {
		data := loader.GetTemplateData()
		for k, v := range data {
			merged[k] = v
		}
	}
	if len(merged) == 0 && h.runtime != nil && h.runtime.TemplateRoot != "" {
		if _, err := h.shims.Stat(h.runtime.TemplateRoot); err == nil {
			loader := NewBlueprintLoader(h.runtime, h.artifactBuilder)
			if loadErr := loader.Load("template", ""); loadErr == nil {
				for k, v := range loader.GetTemplateData() {
					merged[k] = v
				}
			}
		}
	}
	return merged
}

// loadInitBlueprints loads blueprints specified via --blueprint flag before the user blueprint
// is loaded. This ensures the blueprint metadata names are available when creating the minimal
// blueprint. Each blueprint loads under a temporary name derived from the URL. The loader then takes
// the metadata name, so the composer sees one source name. The handler records the final names in
// initLoaderNames in URL order.
func (h *BaseBlueprintHandler) loadInitBlueprints() error {
	h.initLoaderNames = nil
	if len(h.initBlueprintURLs) == 0 {
		return nil
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	storedNames := make([]string, len(h.initBlueprintURLs))

	for idx, url := range h.initBlueprintURLs {
		if url == "" {
			continue
		}
		if !strings.HasPrefix(url, "oci://") {
			continue
		}

		wg.Add(1)
		go func(idx int, blueprintURL string) {
			defer wg.Done()

			tempName := h.getTempSourceName(blueprintURL)
			loader := NewBlueprintLoader(h.runtime, h.artifactBuilder)
			if err := loader.Load(tempName, blueprintURL); err != nil {
				mu.Lock()
				errs = append(errs, werror.Wrap(err, "failed to load init blueprint '%s'", blueprintURL))
				mu.Unlock()
				return
			}

			bp := loader.GetBlueprint()
			if bp != nil && bp.Metadata.Name != "" {
				useMetadataName := bp.Metadata.Name != "template" || h.hasLocalTemplate()
				storageKey := tempName
				if useMetadataName {
					storageKey = bp.Metadata.Name
					for i := range bp.Sources {
						if bp.Sources[i].Name == tempName {
							bp.Sources[i].Name = bp.Metadata.Name
							break
						}
					}
					for i := range bp.TerraformComponents {
						if bp.TerraformComponents[i].Source == tempName {
							bp.TerraformComponents[i].Source = bp.Metadata.Name
						}
					}
					for i := range bp.Kustomizations {
						if bp.Kustomizations[i].Source == tempName {
							bp.Kustomizations[i].Source = bp.Metadata.Name
						}
					}
				}
				loader.sourceName = storageKey
				mu.Lock()
				if _, exists := h.sourceBlueprintLoaders[storageKey]; !exists {
					h.sourceBlueprintLoaders[storageKey] = loader
					storedNames[idx] = storageKey
				}
				mu.Unlock()
			}
		}(idx, url)
	}

	wg.Wait()

	for _, name := range storedNames {
		if name != "" {
			h.initLoaderNames = append(h.initLoaderNames, name)
		}
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}

// getTempSourceName generates a temporary source name from a URL for loading purposes.
// This is only used during initial loading; the actual metadata name will be used after loading.
// Uses artifact.ParseOCIReference for OCI URLs; returns "init-blueprint" when parsing fails or URL is not OCI.
func (h *BaseBlueprintHandler) getTempSourceName(url string) string {
	info, _ := artifact.ParseOCIReference(url)
	if info != nil {
		return info.Name
	}
	return "init-blueprint"
}

// hasLocalTemplate returns true when the runtime has a TemplateRoot and that directory exists.
// When false, init OCI blueprints with metadata.name "template" are stored under URL-derived name
// so the name "template" is not introduced without a local _template.
func (h *BaseBlueprintHandler) hasLocalTemplate() bool {
	if h.runtime == nil || h.runtime.TemplateRoot == "" {
		return false
	}
	_, err := h.shims.Stat(h.runtime.TemplateRoot)
	return err == nil
}

// checkInitialized returns an error when the context has no blueprint source: no init URL, no
// blueprint.yaml in the context directory, and no local _template. Init writes blueprint.yaml only
// after composition succeeds, so this state follows an init that failed or never ran. Without
// the check, the context composes as an empty blueprint. The check is off when
// allowUninitialized or skipValidation is set, or the runtime has no config root. Teardown
// commands skip validation, so they still run on such a context.
func (h *BaseBlueprintHandler) checkInitialized() error {
	if h.allowUninitialized || h.skipValidation || h.runtime == nil || h.runtime.ConfigRoot == "" {
		return nil
	}
	if len(h.initBlueprintURLs) > 0 || h.hasLocalTemplate() {
		return nil
	}
	if h.userBlueprintLoader != nil && h.userBlueprintLoader.GetBlueprint() != nil {
		return nil
	}
	contextName := h.runtime.ContextName
	return werror.New(
		fmt.Sprintf("The context %q has no blueprint.", contextName),
		fmt.Sprintf("Run windsor init %s, and fix any error that it shows.", contextName),
		nil,
	)
}

// configRootIsTemplate reports whether the config root is the local template directory. The
// loader skips the user blueprint in this case, so the template is the top blueprint.
func (h *BaseBlueprintHandler) configRootIsTemplate() bool {
	if h.runtime == nil || h.runtime.ConfigRoot == "" || h.runtime.TemplateRoot == "" {
		return false
	}
	return filepath.Clean(h.runtime.ConfigRoot) == filepath.Clean(h.runtime.TemplateRoot)
}

// loadUser initializes and loads the user blueprint from the config root directory. The user
// blueprint (blueprint.yaml in the context folder) acts as the final override layer in composition,
// allowing users to select specific components, override values, and add custom configurations.
func (h *BaseBlueprintHandler) loadUser() error {
	h.userBlueprintLoader = NewBlueprintLoader(h.runtime, h.artifactBuilder)
	return h.userBlueprintLoader.Load("user", "")
}

// loadSources loads the local template and each source in the user blueprint. The local template
// loads whenever it exists, so a blueprint that lists other sources keeps its own facets. In an
// init-with-URLs flow, loadInitBlueprints owns the template name and this load skips it. Sources
// named "template" load from the local _template directory, and sources with OCI URLs load from the
// registry, in parallel. A source that fails to load, the local template included, returns an error.
// After the direct sources load, it loads the sources that those blueprints reference. With no
// user blueprint, it loads only the local template. When the config root is the template directory,
// as in windsor test, it also loads the OCI sources that the template lists.
func (h *BaseBlueprintHandler) loadSources() error {
	userBp := h.userBlueprintLoader.GetBlueprint()
	if userBp == nil {
		if err := h.loadLocalTemplate(); err != nil {
			return err
		}
		if !h.configRootIsTemplate() {
			return nil
		}
		return h.loadNestedSources()
	}

	if len(h.initBlueprintURLs) == 0 {
		if err := h.loadLocalTemplate(); err != nil {
			return err
		}
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	claimed := make(map[string]bool)

	for _, source := range userBp.Sources {
		if source.Name == "" {
			continue
		}
		mu.Lock()
		_, exists := h.sourceBlueprintLoaders[source.Name]
		if exists || claimed[source.Name] {
			mu.Unlock()
			continue
		}
		claimed[source.Name] = true
		mu.Unlock()

		wg.Add(1)
		go func(src blueprintv1alpha1.Source) {
			defer wg.Done()

			loader := NewBlueprintLoader(h.runtime, h.artifactBuilder)
			var sourceURL string
			if src.Name == "template" {
				sourceURL = ""
			} else if strings.HasPrefix(src.Url, "oci://") {
				pinned, err := h.pinnedSourceURL(src)
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
					return
				}
				sourceURL = pinned
			} else {
				return
			}

			if err := loader.Load(src.Name, sourceURL); err != nil {
				mu.Lock()
				errs = append(errs, werror.Wrap(err, "failed to load source '%s'", src.Name))
				mu.Unlock()
				return
			}

			mu.Lock()
			if _, exists := h.sourceBlueprintLoaders[src.Name]; !exists {
				h.sourceBlueprintLoaders[src.Name] = loader
			}
			mu.Unlock()
		}(source)
	}

	wg.Wait()

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return h.loadNestedSources()
}

// loadLocalTemplate loads the local _template directory as the "template" source when the directory
// exists and no template loader is registered. A template directory without blueprint.yaml loads
// without error. A read or parse error in the template returns an error.
func (h *BaseBlueprintHandler) loadLocalTemplate() error {
	if h.runtime == nil || h.runtime.TemplateRoot == "" {
		return nil
	}
	if _, exists := h.sourceBlueprintLoaders["template"]; exists {
		return nil
	}
	if _, err := h.shims.Stat(h.runtime.TemplateRoot); err != nil {
		return nil
	}
	loader := NewBlueprintLoader(h.runtime, h.artifactBuilder)
	if err := loader.Load("template", ""); err != nil {
		return werror.Wrap(err, "failed to load source 'template'")
	}
	if loader.GetBlueprint() != nil {
		h.sourceBlueprintLoaders["template"] = loader
	}
	return nil
}

// pinnedSourceURL returns the URL that the loader reads for src. Without SetPinSourceDigests it is src.Url.
// With it, a source whose URL has a tag or no reference resolves to a digest, and the loader reads
// oci://<repository>@sha256:<hex>, so the cache and the values come from that artifact.
// A source with ref.semver, ref.commit or ref.tag, or a URL that has a digest, loads as declared. A URL that does not parse loads as declared too, and the loader reports it.
// The method records the declared URL and the digest for applySourcePins.
// When a digest lookup is set and returns a digest for src, the method uses it and resolves no tag.
// The lookup receives the name of src and its repository URL without a tag.
// It does not fall back to a cached digest: a tag that cannot resolve returns an error that names src.
func (h *BaseBlueprintHandler) pinnedSourceURL(src blueprintv1alpha1.Source) (string, error) {
	if !h.pinSourceDigests || src.Ref.SemVer != "" || src.Ref.Commit != "" || src.Ref.Tag != "" {
		return src.Url, nil
	}
	registry, repository, tag, err := h.artifactBuilder.ParseOCIRef(src.Url)
	if err != nil || strings.HasPrefix(tag, "sha256:") {
		return src.Url, nil
	}
	var digest string
	if h.sourceDigestLookup != nil {
		digest, err = h.sourceDigestLookup(src.Name, "oci://"+registry+"/"+repository)
		if err != nil {
			return "", werror.Wrap(err, "failed to read the digest of source '%s' from the cluster", src.Name)
		}
	}
	if digest == "" {
		digest, err = h.artifactBuilder.ResolveDigest(src.Url)
		if err != nil {
			return "", werror.Wrap(err, "failed to resolve the digest of source '%s'", src.Name)
		}
	}
	if !strings.HasPrefix(digest, "sha256:") {
		return "", fmt.Errorf("failed to resolve the digest of source '%s': registry returned %q", src.Name, digest)
	}
	h.pinsMu.Lock()
	h.sourcePins[src.Name] = sourcePin{url: src.Url, digest: digest}
	h.pinsMu.Unlock()
	return "oci://" + artifact.FormatOCIRef(registry, repository, digest), nil
}

// applySourcePins writes the pins of pinnedSourceURL to the composed blueprint.
// Each pinned source gets its Digest and gets back its declared URL, so a Write keeps the tag.
func (h *BaseBlueprintHandler) applySourcePins() {
	if h.composedBlueprint == nil {
		return
	}
	h.pinsMu.Lock()
	defer h.pinsMu.Unlock()
	for i := range h.composedBlueprint.Sources {
		if pin, ok := h.sourcePins[h.composedBlueprint.Sources[i].Name]; ok {
			h.composedBlueprint.Sources[i].Url = pin.url
			h.composedBlueprint.Sources[i].Digest = pin.digest
		}
	}
}

// loadNestedSources recursively loads sources from already-loaded source blueprints until no new
// sources are discovered. This ensures sources referenced within OCI blueprints are also loaded.
func (h *BaseBlueprintHandler) loadNestedSources() error {
	processed := make(map[string]bool)

	for {
		var newSources []blueprintv1alpha1.Source

		for name, loader := range h.sourceBlueprintLoaders {
			if processed[name] {
				continue
			}
			processed[name] = true

			bp := loader.GetBlueprint()
			if bp == nil {
				continue
			}

			for _, source := range bp.Sources {
				if source.Name == "" {
					continue
				}
				if source.Name == "template" && !strings.HasPrefix(source.Url, "oci://") {
					continue
				}
				if _, exists := h.sourceBlueprintLoaders[source.Name]; exists {
					continue
				}
				if !strings.HasPrefix(source.Url, "oci://") {
					continue
				}
				newSources = append(newSources, source)
			}
		}

		if len(newSources) == 0 {
			break
		}

		var wg sync.WaitGroup
		var mu sync.Mutex
		var errs []error

		for _, source := range newSources {
			wg.Add(1)
			go func(src blueprintv1alpha1.Source) {
				defer wg.Done()

				loadURL, err := h.pinnedSourceURL(src)
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
					return
				}
				loader := NewBlueprintLoader(h.runtime, h.artifactBuilder)
				if err := loader.Load(src.Name, loadURL); err != nil {
					mu.Lock()
					errs = append(errs, werror.Wrap(err, "failed to load source '%s'", src.Name))
					mu.Unlock()
					return
				}

				mu.Lock()
				if _, exists := h.sourceBlueprintLoaders[src.Name]; !exists {
					h.sourceBlueprintLoaders[src.Name] = loader
				}
				mu.Unlock()
			}(source)
		}

		wg.Wait()

		if len(errs) > 0 {
			return errors.Join(errs...)
		}
	}

	return nil
}

// orderLoadersByDependency returns loaders sorted so that a source is processed before any source
// that lists it in its blueprint's Sources, letting a downstream source's facets read config an
// upstream source derived. It is a Kahn topological sort keyed by loader name; ready nodes are
// drained alphabetically, with userLoaderName forced last (the final override layer), for a
// deterministic order. Edges to names not present among the loaders are ignored, and a dependency
// cycle falls back to appending the unresolved loaders in stable name order rather than dropping them.
func orderLoadersByDependency(loaders []BlueprintLoader, names map[BlueprintLoader]string, userLoaderName string) []BlueprintLoader {
	byName := make(map[string]BlueprintLoader, len(loaders))
	for _, l := range loaders {
		byName[names[l]] = l
	}

	indegree := make(map[string]int, len(loaders))
	for _, l := range loaders {
		indegree[names[l]] = 0
	}
	dependents := make(map[string][]string)
	for _, l := range loaders {
		name := names[l]
		bp := l.GetBlueprint()
		if bp == nil {
			continue
		}
		seen := make(map[string]bool)
		for _, s := range bp.Sources {
			dep := s.Name
			if dep == "" || dep == name || seen[dep] {
				continue
			}
			if _, ok := byName[dep]; !ok {
				continue
			}
			seen[dep] = true
			dependents[dep] = append(dependents[dep], name)
			indegree[name]++
		}
	}

	sortReady := func(s []string) {
		sort.Slice(s, func(i, j int) bool {
			if (s[i] == userLoaderName) != (s[j] == userLoaderName) {
				return s[j] == userLoaderName
			}
			return s[i] < s[j]
		})
	}

	var ready []string
	for name, d := range indegree {
		if d == 0 {
			ready = append(ready, name)
		}
	}
	sortReady(ready)

	order := make([]BlueprintLoader, 0, len(loaders))
	processed := make(map[string]bool, len(loaders))
	for len(ready) > 0 {
		name := ready[0]
		ready = ready[1:]
		if processed[name] {
			continue
		}
		processed[name] = true
		order = append(order, byName[name])
		for _, dependent := range dependents[name] {
			indegree[dependent]--
			if indegree[dependent] == 0 {
				ready = append(ready, dependent)
			}
		}
		sortReady(ready)
	}

	if len(order) < len(loaders) {
		remaining := make([]string, 0, len(loaders)-len(order))
		for _, l := range loaders {
			if name := names[l]; !processed[name] {
				remaining = append(remaining, name)
			}
		}
		sortReady(remaining)
		for _, name := range remaining {
			order = append(order, byName[name])
			processed[name] = true
		}
	}

	return order
}
