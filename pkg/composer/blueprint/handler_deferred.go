// The handler_deferred file holds deferred-value resolution for the BlueprintHandler.
// It provides the resolution of deferred substitutions after terraform outputs exist.
// It renders post-run messages against the resolved scope.
// It marks ConfigMap entries as deferred when they take a value from a deferred substitution.

package blueprint

import (
	"fmt"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Private Methods
// =============================================================================

// resolveDeferredSubstitutions evaluates the deferred substitutions again with evaluateDeferred=true,
// so terraform_output() and similar helpers read the applied outputs. It covers global substitutions,
// ConfigMaps, kustomization substitutions, flux system tier substitutions, and flux system ConfigMap
// data. It skips substitutions that resolved during composition. The first error names its path.
func (h *BaseBlueprintHandler) resolveDeferredSubstitutions() error {
	if h.runtime == nil || h.runtime.Evaluator == nil || h.composedBlueprint == nil {
		return nil
	}

	deferred := h.GetDeferredPaths()
	if len(deferred) == 0 {
		return nil
	}

	bp := h.composedBlueprint

	for key, value := range bp.Substitutions {
		if !deferred["substitutions."+key] {
			continue
		}
		str, err := h.resolveDeferred(value)
		if err != nil {
			return werror.Wrap(err, "substitutions.%s", key)
		}
		bp.Substitutions[key] = str
	}

	for name, configMap := range bp.ConfigMaps {
		for key, value := range configMap {
			if !deferred["configmaps."+name+"."+key] {
				continue
			}
			str, err := h.resolveDeferred(value)
			if err != nil {
				return werror.Wrap(err, "configmaps.%s.%s", name, key)
			}
			bp.ConfigMaps[name][key] = str
		}
	}

	for i := range bp.Kustomizations {
		k := &bp.Kustomizations[i]
		for key, value := range k.Substitutions {
			if !deferred["kustomize."+k.Name+".substitutions."+key] {
				continue
			}
			str, err := h.resolveDeferred(value)
			if err != nil {
				return werror.Wrap(err, "kustomize.%s.substitutions.%s", k.Name, key)
			}
			k.Substitutions[key] = str
		}
	}

	for i := range bp.FluxSystems {
		sys := &bp.FluxSystems[i]
		if sys.Install != nil {
			for key, value := range sys.Install.Substitutions {
				if !deferred["flux."+sys.Name+".install.substitutions."+key] {
					continue
				}
				str, err := h.resolveDeferred(value)
				if err != nil {
					return werror.Wrap(err, "flux.%s.install.substitutions.%s", sys.Name, key)
				}
				sys.Install.Substitutions[key] = str
			}
		}
		for name, entry := range sys.ConfigMaps {
			prefix := fluxConfigMapDataPrefix(sys.Name, name)
			for key, value := range entry.Data {
				if !deferred[prefix+key] {
					continue
				}
				str, err := h.resolveDeferred(value)
				if err != nil {
					return werror.Wrap(err, "%s%s", prefix, key)
				}
				entry.Data[key] = str
			}
		}
		for j := range sys.Resources {
			v := &sys.Resources[j]
			resourcesPrefix := fluxResourcesSubstitutionPrefix(sys.Name, v.Name)
			for key, value := range v.Substitutions {
				if !deferred[resourcesPrefix+key] {
					continue
				}
				str, err := h.resolveDeferred(value)
				if err != nil {
					return werror.Wrap(err, "%s%s", resourcesPrefix, key)
				}
				v.Substitutions[key] = str
			}
		}
	}

	return nil
}

// resolveDeferred evaluates a single expression with evaluateDeferred=true using the composed
// scope. Returns the resolved string on success, or an error when the expression cannot be
// evaluated (e.g. terraform_output() references a missing module output, or terraform itself
// errors). Operators with a legitimately-optional reference should write `?? <fallback>` in the
// expression itself; nil from the evaluator (with no coalesce) renders as the empty string here,
// which is the operator's explicit choice rather than a silent failure.
func (h *BaseBlueprintHandler) resolveDeferred(expr string) (string, error) {
	resolved, err := h.runtime.Evaluator.Evaluate(expr, "", h.composedScope, true)
	if err != nil {
		return "", err
	}
	if resolved == nil {
		return "", nil
	}
	if str, ok := resolved.(string); ok {
		return str, nil
	}
	return fmt.Sprintf("%v", resolved), nil
}

// resolveMessages renders the post-run messages of the composed blueprint against the resolved scope.
// It drops a message whose When is false or not a boolean, and interpolates the Text of the rest.
// Kept messages have When cleared and Text replaced. It removes duplicate text and keeps the facet
// order. An evaluation error returns before anything reaches the operator or the cluster.
func (h *BaseBlueprintHandler) resolveMessages() error {
	if h.runtime == nil || h.runtime.Evaluator == nil || h.composedBlueprint == nil {
		return nil
	}
	bp := h.composedBlueprint
	if len(bp.Messages) == 0 {
		return nil
	}

	rendered := make([]blueprintv1alpha1.Message, 0, len(bp.Messages))
	seen := make(map[string]bool)
	for _, msg := range bp.Messages {
		if msg.When != "" {
			cond, err := h.runtime.Evaluator.Evaluate("${"+msg.When+"}", "", h.composedScope, true)
			if err != nil {
				return werror.Wrap(err, "message when %q", msg.When)
			}
			if b, ok := cond.(bool); !ok || !b {
				continue
			}
		}
		text, err := h.resolveDeferred(msg.Text)
		if err != nil {
			return werror.Wrap(err, "message text %q", msg.Text)
		}
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		rendered = append(rendered, blueprintv1alpha1.Message{Text: text})
	}
	bp.Messages = rendered
	return nil
}

// deriveConfigMapDeferredPaths propagates deferred status to ConfigMap entries that inherited
// values from deferred substitutions. The composer copies blueprint.Substitutions into
// values-common and kustomization substitutions into per-kustomization ConfigMaps; this
// method marks the corresponding "configmaps.<name>.<key>" paths as deferred so that
// resolveDeferredSubstitutions and applyDeferredPathsToBlueprint handle them correctly.
func (h *BaseBlueprintHandler) deriveConfigMapDeferredPaths() {
	bp := h.composedBlueprint
	if bp == nil || len(bp.ConfigMaps) == 0 {
		return
	}

	h.deferredPathsMu.Lock()
	defer h.deferredPathsMu.Unlock()

	for name, configMap := range bp.ConfigMaps {
		for key, value := range configMap {
			if value != deferredPlaceholder {
				continue
			}
			if h.deferredPaths == nil {
				h.deferredPaths = make(map[string]bool)
			}
			h.deferredPaths["configmaps."+name+"."+key] = true
		}
	}
}

// fluxConfigMapScopeName returns the name of the first tier of the flux system in rest, when rest is
// a "<system>.configmaps.<name>.<key>" path. The first tier applies the ConfigMaps of the system.
func (h *BaseBlueprintHandler) fluxConfigMapScopeName(rest string) (string, bool) {
	system, _, ok := strings.Cut(rest, ".configmaps.")
	if !ok || h.composedBlueprint == nil {
		return "", false
	}
	for _, sys := range h.composedBlueprint.FluxSystems {
		if sys.Name != system {
			continue
		}
		if tiers := sys.TierNames(); len(tiers) > 0 {
			return tiers[0], true
		}
	}
	return "", false
}

// =============================================================================
// Helpers
// =============================================================================

// fluxTierScopeName converts a "flux."-prefixed deferred path's remainder (for example
// "database.install.substitutions.cert" or "database.resources-primary.substitutions.cert") to
// the compiled Kustomization name compileFluxSystemTiers produces for that tier ("database-install"
// or "database-resources-primary"). Returns false when rest is not a recognized tier-substitution
// path.
func fluxTierScopeName(rest string) (string, bool) {
	withoutSubs, _, ok := strings.Cut(rest, ".substitutions.")
	if !ok {
		return "", false
	}
	system, tier, ok := strings.Cut(withoutSubs, ".")
	if !ok {
		return "", false
	}
	return system + "-" + tier, true
}
