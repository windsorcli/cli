// The bootstrap methods of the Provisioner apply a blueprint for the first time.
// It provides Bootstrap, an alias for Up, and BuildBootstrapSummary.
// It applies the backend components with a local backend and migrates their state to the configured backend.
// Then it applies the other components against the configured backend.

package provisioner

import (
	"context"
	"fmt"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
)

// =============================================================================
// Types
// =============================================================================

// BootstrapSummary describes the operator-visible intent of a bootstrap call.
type BootstrapSummary struct {
	ContextName string
	BackendType string
	Terraform   []BootstrapTerraformEntry
	Kustomize   []string
}

// BootstrapTerraformEntry is a single row in the Terraform section of the bootstrap summary.
type BootstrapTerraformEntry struct {
	ComponentID string
	Path        string
}

// BootstrapConfirmFn receives the bootstrap summary and returns true to proceed.
type BootstrapConfirmFn func(*BootstrapSummary) bool

// =============================================================================
// Public Methods
// =============================================================================

// Bootstrap brings up a context's infrastructure end-to-end; it is a thin alias for Up — see
// Up's doc for the backend pivot. Kept as a distinct, self-documenting entry point for
// `windsor bootstrap`'s explicit-confirmation flow. Returns (halted, err); halted=true means
// an inner apply call stopped cleanly after a component (e.g. cluster reachability needs
// operator action), leaving bootstrap partially complete until the operator re-runs it.
func (i *Provisioner) Bootstrap(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
	return i.Up(ctx, blueprint, onApply...)
}

// BuildBootstrapSummary constructs the operator-visible intent description for a bootstrap,
// independent of any Provisioner instance so the project layer can render the plan before
// committing to privileged work. The CRD layers are materialized via withCrdLayer so the bootstrap
// plan lists the synthesized "crds"/"crds-<source>" kustomizations the stack installs, matching what
// `windsor plan` shows rather than hiding them until apply.
func BuildBootstrapSummary(blueprint *blueprintv1alpha1.Blueprint, contextName, backendType string) *BootstrapSummary {
	summary := &BootstrapSummary{
		ContextName: contextName,
		BackendType: backendType,
	}
	if summary.BackendType == "" {
		summary.BackendType = "local"
	}
	for _, c := range blueprint.TerraformComponents {
		if c.Enabled != nil && !c.Enabled.IsEnabled() {
			continue
		}
		summary.Terraform = append(summary.Terraform, BootstrapTerraformEntry{
			ComponentID: c.GetID(),
			Path:        c.Path,
		})
	}
	for _, k := range withCrdLayer(blueprint).Kustomizations {
		if !k.IsDisabled() {
			summary.Kustomize = append(summary.Kustomize, k.Name)
		}
	}
	return summary
}

// =============================================================================
// Private Methods
// =============================================================================

// applyWithBackendPivot sets a local backend, migrates the backend components to it, and applies
// them. Then it migrates them to the configured backend and applies the other components against
// it. It removes the local state file of a backend component only after the copy matches, as
// verifyStateCopy describes. It gives the same result whether the backend exists or not. When a
// hook halts the backend apply, it stops before the migration. It calls applyDirect, not Up, so it
// does not recurse. Before the first migration, it resets each pointer that strandedPointers returns
// to local.
func (i *Provisioner) applyWithBackendPivot(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, backendComponents []*blueprintv1alpha1.TerraformComponent, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
	backendComponentsBP := blueprintWithComponents(blueprint, backendComponents)
	nonBackendBP := blueprintWithoutComponents(blueprint, backendComponents)

	stranded, err := i.strandedPointers(blueprint, backendComponents)
	if err != nil {
		return false, err
	}

	var backendHalted bool
	if err := i.withBackendOverride(ctx, "backend-pivot", func() error {
		for _, componentID := range stranded {
			if err := i.InitComponent(backendComponentsBP, componentID); err != nil {
				return werror.Wrap(err, "error resetting backend pointer of %s", componentID)
			}
		}
		if _, err := i.MigrateState(ctx, backendComponentsBP); err != nil {
			return err
		}
		halted, err := i.applyDirect(ctx, backendComponentsBP, onApply...)
		if err != nil {
			return err
		}
		backendHalted = halted
		return nil
	}); err != nil {
		return false, err
	}
	if backendHalted {
		return true, nil
	}

	sources := make(map[string]*terraforminfra.StateSnapshot, len(backendComponents))
	for _, c := range backendComponents {
		source, err := i.TerraformStack.LocalStateSnapshot(c.GetID())
		if err != nil {
			return false, err
		}
		sources[c.GetID()] = source
	}
	if err := i.moveFromLocal(ctx, backendComponentsBP, sources); err != nil {
		return false, err
	}

	if len(nonBackendBP.TerraformComponents) == 0 {
		return false, nil
	}
	return i.applyDirect(ctx, nonBackendBP, onApply...)
}

// moveFromLocal moves the state of every component in blueprint from local to the configured backend.
// sources holds the local state of each one. It removes a local state file only after the copy
// matches. After an error, every backend pointer is local again, so the next apply starts over.
func (i *Provisioner) moveFromLocal(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, sources map[string]*terraforminfra.StateSnapshot) error {
	var moved []string
	if err := i.withHeldPointers(enabledTerraformIDs(blueprint), func() error {
		skipped, err := i.MigrateState(ctx, blueprint)
		if err != nil {
			return err
		}
		if len(skipped) > 0 {
			return fmt.Errorf("backend migration skipped components after a successful local apply: %v — their directories should have been materialised by the local apply", skipped)
		}
		to := i.configuredBackendType()
		for _, c := range blueprint.TerraformComponents {
			source := sources[c.GetID()]
			if source == nil || source.Resources == 0 {
				continue
			}
			if err := i.verifyStateCopy(ctx, blueprint, c.GetID(), source, "local", to); err != nil {
				return err
			}
			moved = append(moved, c.GetID())
		}
		return nil
	}); err != nil {
		return err
	}
	for _, id := range moved {
		if err := i.RemoveLocalState(id); err != nil {
			presenter.Warn(ctx, fmt.Sprintf("failed to remove local state file for %q after migration: %v", id, err))
		}
	}
	return nil
}

// backendHoldsState reports whether the configured remote backend holds state with resources for
// every backend component. It returns false when a probe fails, because a missing bucket, a missing
// cluster, and a credential error all fail the probe the same way; the pivot then runs as it does
// for a new context. A component with no remote state, or with local state only, also returns
// false. Call it before any backend override.
func (i *Provisioner) backendHoldsState(blueprint *blueprintv1alpha1.Blueprint, backendComponents []*blueprintv1alpha1.TerraformComponent) bool {
	for _, c := range backendComponents {
		if c.Enabled != nil && !c.Enabled.IsEnabled() {
			continue
		}
		hasRemote, err := i.HasRemoteState(blueprint, c.GetID())
		if err != nil || !hasRemote {
			return false
		}
	}
	return true
}

// strandedPointers returns the enabled backend components whose state did not leave the local file.
// The backend pointer of such a component names the configured backend, and its local state file
// has resources. A successful probe also finds no state in the configured backend. A failed probe
// keeps the pointer, because the configured backend can hold state that Windsor cannot read.
// Call it before any backend override.
func (i *Provisioner) strandedPointers(blueprint *blueprintv1alpha1.Blueprint, backendComponents []*blueprintv1alpha1.TerraformComponent) ([]string, error) {
	to := i.configuredBackendType()
	var stranded []string
	for _, c := range backendComponents {
		if c.Enabled != nil && !c.Enabled.IsEnabled() {
			continue
		}
		componentID := c.GetID()
		pointer, err := i.TerraformStack.BackendPointerType(componentID)
		if err != nil {
			return nil, err
		}
		if pointer != to {
			continue
		}
		hasLocal, err := i.HasLocalStateWithResources(componentID)
		if err != nil {
			return nil, werror.Wrap(err, "error inspecting local state for %s", componentID)
		}
		if !hasLocal {
			continue
		}
		hasRemote, err := i.HasRemoteState(blueprint, componentID)
		if err != nil || hasRemote {
			continue
		}
		stranded = append(stranded, componentID)
	}
	return stranded, nil
}

// withBackendOverride sets terraform.backend.type to "local" while fn runs, as withBackendType describes.
func (i *Provisioner) withBackendOverride(ctx context.Context, opLabel string, fn func() error) error {
	return i.withBackendType(ctx, "local", opLabel, fn)
}

// withBackendType sets terraform.backend.type to backendType while fn runs, then restores the
// previous value. A failure to restore the value is reported as a warning in ctx.
func (i *Provisioner) withBackendType(ctx context.Context, backendType, opLabel string, fn func() error) error {
	original := i.configHandler.GetTerraformBackendType()
	if err := i.configHandler.Set("terraform.backend.type", backendType); err != nil {
		return werror.Wrap(err, "failed to override backend for %s", opLabel)
	}
	defer func() {
		if err := i.configHandler.Set("terraform.backend.type", original); err != nil {
			presenter.Warn(ctx, fmt.Sprintf("failed to restore terraform.backend.type to %q after %s: %v", original, opLabel, err))
		}
	}()
	return fn()
}

// =============================================================================
// Helpers
// =============================================================================

// blueprintWithComponents returns a shallow copy of bp containing only the given
// terraform components, in their order in the slice. Non-terraform fields are shared.
func blueprintWithComponents(bp *blueprintv1alpha1.Blueprint, components []*blueprintv1alpha1.TerraformComponent) *blueprintv1alpha1.Blueprint {
	cp := *bp
	cp.TerraformComponents = make([]blueprintv1alpha1.TerraformComponent, len(components))
	for i, c := range components {
		cp.TerraformComponents[i] = *c
	}
	return &cp
}

// blueprintWithoutComponents returns a shallow copy of bp with the given terraform
// components removed, preserving declaration order of the survivors.
func blueprintWithoutComponents(bp *blueprintv1alpha1.Blueprint, components []*blueprintv1alpha1.TerraformComponent) *blueprintv1alpha1.Blueprint {
	exclude := make(map[string]bool, len(components))
	for _, c := range components {
		exclude[c.GetID()] = true
	}
	cp := *bp
	cp.TerraformComponents = make([]blueprintv1alpha1.TerraformComponent, 0, len(bp.TerraformComponents))
	for _, c := range bp.TerraformComponents {
		if !exclude[c.GetID()] {
			cp.TerraformComponents = append(cp.TerraformComponents, c)
		}
	}
	return &cp
}
