// The backend move methods of the Provisioner move terraform state after terraform.backend.type changes.
// They find the components whose state is still in the previous backend, then move and verify that state.
// The plan methods use them to plan each component against the backend that holds its state.

package provisioner

import (
	"context"
	"errors"
	"fmt"
	"slices"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
	terraformruntime "github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Types
// =============================================================================

// BackendMove describes a pending change of the terraform backend type. To is the configured backend
// type. Components lists the components with a pending move, in blueprint order.
type BackendMove struct {
	To         string
	Components []ComponentMove
}

// ComponentMove names one component with a pending move and the backend type that holds its state.
type ComponentMove struct {
	ID   string
	From string
}

// namespaceMove names one component whose state is in another kubernetes backend namespace than the
// configured one. From is the namespace that holds the state.
type namespaceMove struct {
	id   string
	from string
}

// =============================================================================
// Public Methods
// =============================================================================

// PendingBackendMove returns the enabled components whose terraform state is in another backend than
// the configured one. A component has a pending move when its backend pointer names another backend
// type and that backend holds its state. Local state with no pointer also counts as a move from local.
// It reads files only and runs no terraform command. It returns nil when no move is pending.
func (i *Provisioner) PendingBackendMove(blueprint *blueprintv1alpha1.Blueprint) (*BackendMove, error) {
	if blueprint == nil {
		return nil, fmt.Errorf("blueprint not provided")
	}
	if err := i.ensureTerraformStack(); err != nil {
		return nil, err
	}
	if i.TerraformStack == nil {
		return nil, nil
	}
	to := i.configuredBackendType()
	var move *BackendMove
	for _, c := range blueprint.TerraformComponents {
		if c.Enabled != nil && !c.Enabled.IsEnabled() {
			continue
		}
		from, err := i.pendingMoveSource(c.GetID(), to)
		if err != nil {
			return nil, err
		}
		if from == "" {
			continue
		}
		if move == nil {
			move = &BackendMove{To: to}
		}
		move.Components = append(move.Components, ComponentMove{ID: c.GetID(), From: from})
	}
	return move, nil
}

// Sources returns each backend type that holds the state of a pending component, once, in the
// order of the first component that uses it.
func (m *BackendMove) Sources() []string {
	var sources []string
	for _, c := range m.Components {
		if !slices.Contains(sources, c.From) {
			sources = append(sources, c.From)
		}
	}
	return sources
}

// =============================================================================
// Private Methods
// =============================================================================

// configuredBackendType returns the configured terraform backend type, or local when none is set.
func (i *Provisioner) configuredBackendType() string {
	if backendType := i.configHandler.GetTerraformBackendType(); backendType != "" {
		return backendType
	}
	return "local"
}

// pendingMoveSource returns the backend type that holds the state of the component when it is not to.
// It returns "" when no move is pending. A local pointer, or no pointer, counts only when the local
// state file has resources. The none backend type never takes part in a move.
func (i *Provisioner) pendingMoveSource(componentID, to string) (string, error) {
	if to == "none" {
		return "", nil
	}
	pointer, err := i.TerraformStack.BackendPointerType(componentID)
	if err != nil {
		return "", err
	}
	source, err := terraformruntime.PendingMoveSource(pointer, to, func() (bool, error) {
		return i.TerraformStack.HasLocalStateWithResources(componentID)
	})
	if err != nil {
		return "", werror.Wrap(err, "error inspecting local state for %s", componentID)
	}
	return source, nil
}

// withHeldPointers runs move and keeps the old backend pointer of each component until move returns.
// move must check the copied state itself. When it fails, each component points at its old backend
// again. That way the next apply repeats the move, and no apply starts from an unchecked state.
func (i *Provisioner) withHeldPointers(blueprint *blueprintv1alpha1.Blueprint, ids []string, move func() error) (err error) {
	var finish []func(moved bool) error
	defer func() {
		for _, fn := range finish {
			if finishErr := fn(err == nil); finishErr != nil {
				err = errors.Join(err, finishErr)
			}
		}
	}()
	for _, id := range ids {
		fn, err := i.TerraformStack.HoldBackendPointer(blueprint, id)
		if err != nil {
			return err
		}
		finish = append(finish, fn)
	}
	return move()
}

// checkBackendMoveReachable returns an error when the move of any component reads or writes the
// kubernetes backend and Windsor cannot reach the cluster. It ignores the backend components that
// applyWithBackendPivot moves itself, because the pivot creates the backend before it moves them.
// It runs before any change, so a refused run changes nothing.
func (i *Provisioner) checkBackendMoveReachable(blueprint *blueprintv1alpha1.Blueprint) error {
	move, err := i.PendingBackendMove(blueprint)
	if err != nil || move == nil {
		return err
	}
	tier := i.backendTierIDs(blueprint)
	for _, c := range move.Components {
		if slices.Contains(tier, c.ID) || (c.From != "kubernetes" && move.To != "kubernetes") {
			continue
		}
		if i.clusterReachable() {
			return nil
		}
		return unreachableMoveError(c.From, move.To)
	}
	return nil
}

// moveBackendState moves the state of each enabled component with a pending move to the configured
// backend, as moveComponentState describes. A component with no backend pointer moves the same way.
// A component whose pointer already names the configured backend but still has a local state file
// finishes an interrupted move, as finishMove describes.
func (i *Provisioner) moveBackendState(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint) error {
	to := i.configuredBackendType()
	if to == "none" {
		return nil
	}
	movedFromKubernetes := false
	for _, c := range blueprint.TerraformComponents {
		if c.Enabled != nil && !c.Enabled.IsEnabled() {
			continue
		}
		componentID := c.GetID()
		pointer, err := i.TerraformStack.BackendPointerType(componentID)
		if err != nil {
			return err
		}
		from, err := i.pendingMoveSource(componentID, to)
		if err != nil {
			return err
		}
		switch {
		case from != "":
			if err := i.moveComponentState(ctx, blueprint, componentID, from, to); err != nil {
				return err
			}
			movedFromKubernetes = movedFromKubernetes || from == "kubernetes"
		case to != "local" && pointer == to:
			if err := i.finishMove(ctx, blueprint, componentID, to); err != nil {
				return err
			}
		}
	}
	if movedFromKubernetes {
		presenter.Message(ctx, "The terraform state Secrets stay in the cluster. Windsor does not delete them.")
	}
	return nil
}

// namespaceMoves returns the enabled components outside the backend tier whose state is in another
// kubernetes backend namespace than the configured one, in blueprint order. It returns nothing when
// the backend type is not kubernetes or the blueprint declares no backend. It reads files only.
func (i *Provisioner) namespaceMoves(blueprint *blueprintv1alpha1.Blueprint) ([]namespaceMove, error) {
	if i.configuredBackendType() != "kubernetes" {
		return nil, nil
	}
	tier := i.backendTierIDs(blueprint)
	if len(tier) == 0 {
		return nil, nil
	}
	var moves []namespaceMove
	for _, id := range enabledTerraformIDs(blueprint) {
		if slices.Contains(tier, id) {
			continue
		}
		from, changed, err := i.TerraformStack.KubernetesNamespaceChange(id)
		if err != nil {
			return nil, err
		}
		if changed {
			moves = append(moves, namespaceMove{id: id, from: from})
		}
	}
	return moves, nil
}

// moveNamespaceStateToLocal moves the state of each component that namespaceMoves returns to local.
// Up runs it before the backend tier applies. A tier apply can replace the old namespace, and that
// replacement deletes every terraform state Secret in it. The next write moves each local state to
// the configured namespace, as moveBackendState describes. Each move reads the old state first and
// compares the local copy with it, as stateCopyMatches describes. A failed move returns an error
// before any component applies.
func (i *Provisioner) moveNamespaceStateToLocal(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint) error {
	if err := i.ensureTerraformStack(); err != nil {
		return err
	}
	if i.TerraformStack == nil {
		return nil
	}
	moves, err := i.namespaceMoves(blueprint)
	if err != nil || len(moves) == 0 {
		return err
	}
	to := i.configHandler.GetString("terraform.backend.kubernetes.namespace")
	return i.withBackendOverride(ctx, "namespace move", func() error {
		for _, m := range moves {
			if err := i.moveNamespaceComponentToLocal(ctx, blueprint, m.id, m.from); err != nil {
				return werror.New(
					fmt.Sprintf("could not move the terraform state of %s from namespace %s to local before the namespace changes to %s: %v", m.id, m.from, to, err),
					fmt.Sprintf("Windsor applied no component, and namespace %s keeps the state. Correct the cause, then run windsor apply again. To stop the change, set terraform.backend.kubernetes.namespace back to %s.", m.from, m.from),
					err,
				)
			}
		}
		return nil
	})
}

// moveNamespaceComponentToLocal moves the state of one component from the kubernetes backend
// namespace from to local with terraform init -migrate-state -force-copy. The caller sets the local
// backend type. It returns an error before the copy when a local state file blocks it, as
// checkLocalDestination describes. It returns an error when the local copy does not match the old state.
func (i *Provisioner) moveNamespaceComponentToLocal(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, componentID, from string) error {
	message := fmt.Sprintf("Moving terraform state of %s from namespace %s to local", componentID, from)
	return presenter.Track(ctx, "terraform:"+componentID, message, func(ctx context.Context) error {
		source, err := i.stateSnapshotIn(ctx, blueprint, componentID, "kubernetes")
		if err != nil {
			return werror.Wrap(err, "error reading the kubernetes state of %s", componentID)
		}
		if source != nil {
			destination, err := i.TerraformStack.LocalStateSnapshot(componentID)
			if err != nil {
				return err
			}
			if err := checkLocalDestination(componentID, from, source, destination); err != nil {
				return err
			}
		}
		return i.withHeldPointers(blueprint, []string{componentID}, func() error {
			if err := i.TerraformStack.MigrateComponentState(blueprint, componentID); err != nil {
				return err
			}
			if source == nil {
				return nil
			}
			return i.verifyStateCopy(ctx, blueprint, componentID, source, "kubernetes", "local")
		})
	})
}

// reconfigureBackendTier points each backend tier component in ids at the configured kubernetes
// backend location when its backend pointer names another namespace or secret suffix. It does
// nothing when the configured backend type is not kubernetes. For each such component:
//   - It skips the component when it cannot read the configured location and the cluster is not
//     reachable or the namespace changed. The backend pivot creates the new namespace and moves the
//     state. It returns an error for any other failed read.
//   - It reconfigures with no copy when the configured location holds resources, unless
//     tierCopyIncomplete finds that an earlier move did not finish there.
//   - It returns an error when it cannot read the location in the pointer.
//   - It moves the state when only the location in the pointer holds resources, as
//     moveTierComponentState describes.
//   - It reconfigures with no copy when neither location holds resources.
func (i *Provisioner) reconfigureBackendTier(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, ids []string) error {
	if i.configuredBackendType() != "kubernetes" {
		return nil
	}
	if err := i.ensureTerraformStack(); err != nil {
		return err
	}
	if i.TerraformStack == nil {
		return nil
	}
	for _, id := range ids {
		previous, changed, err := i.TerraformStack.KubernetesLocationChange(id)
		if err != nil {
			return err
		}
		if !changed {
			continue
		}
		configured, err := i.TerraformStack.ConfiguredStateSnapshot(blueprint, id)
		if err != nil {
			skip, checkErr := i.skipUnreadableTierLocation(id)
			if checkErr != nil {
				return checkErr
			}
			if skip {
				continue
			}
			return backendReadError("kubernetes", id, err)
		}
		if configured != nil && configured.Resources > 0 && !i.tierCopyIncomplete(blueprint, id, previous, configured) {
			if err := i.TerraformStack.ReconfigureBackend(blueprint, id); err != nil {
				return err
			}
			presenter.Message(ctx, fmt.Sprintf("Pointed the backend of %s at the configured location, which holds its state. The state at %s stays.", id, previous))
			continue
		}
		source, err := i.TerraformStack.KubernetesStateSnapshot(blueprint, id, previous)
		if err != nil {
			return werror.New(
				fmt.Sprintf("could not read the terraform state of %s at %s, which its backend pointer names: %v", id, previous, err),
				fmt.Sprintf("The configured location holds no state for %s. When the old location no longer exists, remove the backend pointer .terraform/%s/terraform.tfstate in the context directory. Then run the command again.", id, id),
				err,
			)
		}
		if source == nil || source.Resources == 0 {
			if err := i.TerraformStack.ReconfigureBackend(blueprint, id); err != nil {
				return err
			}
			continue
		}
		if err := i.moveTierComponentState(ctx, blueprint, id, previous.String(), source, configured); err != nil {
			return err
		}
	}
	return nil
}

// tierCopyIncomplete reports whether configured is an older or a short copy of the state at previous.
// It's false when nobody can read previous, which is normal after that location is gone.
func (i *Provisioner) tierCopyIncomplete(blueprint *blueprintv1alpha1.Blueprint, id string, previous terraforminfra.KubernetesLocation, configured *terraforminfra.StateSnapshot) bool {
	source, err := i.TerraformStack.KubernetesStateSnapshot(blueprint, id, previous)
	if err != nil || source == nil || source.Lineage != configured.Lineage {
		return false
	}
	return source.Serial > configured.Serial || shortCopy(source, configured)
}

// skipUnreadableTierLocation reports whether reconfigureBackendTier skips a backend tier component
// whose configured location it cannot read. It returns true when the cluster is not reachable or the
// kubernetes namespace of the component changed.
func (i *Provisioner) skipUnreadableTierLocation(id string) (bool, error) {
	if !i.clusterReachable() {
		return true, nil
	}
	_, changed, err := i.TerraformStack.KubernetesNamespaceChange(id)
	return changed, err
}

// moveTierComponentState moves the state of a backend tier component from the location in its
// backend pointer to the configured kubernetes backend location. It copies only when
// moveDestinationCheck allows it, and returns an error otherwise. It reads the configured location
// after the copy and returns an error when the copy does not match, as stateCopyMatches describes.
func (i *Provisioner) moveTierComponentState(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, id, previous string, source, destination *terraforminfra.StateSnapshot) error {
	copyState, err := moveDestinationCheck(id, previous, "configured location", "set the kubernetes backend configuration back to "+previous, source, destination)
	if err != nil {
		return err
	}
	if !copyState {
		return werror.New(
			fmt.Sprintf("the configured kubernetes backend location of %s holds state that is the same as or newer than its state at %s (%s; %s)", id, previous, describeState(previous, source), describeState("configured location", destination)),
			"Windsor moved no state. Choose the state to keep and remove the other one. Then run the command again.",
			nil,
		)
	}
	message := fmt.Sprintf("Moving terraform state of %s from %s to the configured location", id, previous)
	return presenter.Track(ctx, "terraform:"+id, message, func(ctx context.Context) error {
		return i.withHeldPointers(blueprint, []string{id}, func() error {
			if err := i.MigrateComponentState(blueprint, id); err != nil {
				return err
			}
			copied, err := i.TerraformStack.ConfiguredStateSnapshot(blueprint, id)
			if err != nil {
				return werror.Wrap(err, "error reading the terraform state of %s after the move", id)
			}
			return stateCopyError(id, source, copied, previous, "the configured location")
		})
	})
}

// moveComponentState moves the state of one component from the from backend to the to backend with
// terraform init -migrate-state -force-copy. It reads the source state and the destination state
// first, and copies only when moveDestinationCheck allows it. It reads the copy after, and returns
// an error when the copy does not match, as stateCopyMatches describes. It removes the local state
// file only after the copy matches. It does nothing when the source backend holds no state.
func (i *Provisioner) moveComponentState(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, componentID, from, to string) error {
	source, err := i.stateSnapshotIn(ctx, blueprint, componentID, from)
	if err != nil {
		return werror.Wrap(err, "error reading the %s state of %s", from, componentID)
	}
	if source == nil {
		return nil
	}
	destination, err := i.stateSnapshotIn(ctx, blueprint, componentID, to)
	if err != nil {
		return backendReadError(to, componentID, err)
	}
	copyState, err := moveDestinationCheck(componentID, from, to, "set terraform.backend.type to "+from, source, destination)
	if err != nil {
		return err
	}
	if !copyState {
		presenter.Warn(ctx, fmt.Sprintf("the %s state of %q is the same as or newer than its %s state (%s; %s). Windsor does not copy the %s state. Remove the %s state when the %s state is correct.", to, componentID, from, describeState(from, source), describeState(to, destination), from, from, to))
		return nil
	}
	message := fmt.Sprintf("Moving terraform state of %s from %s to %s", componentID, from, to)
	return presenter.Track(ctx, "terraform:"+componentID, message, func(ctx context.Context) error {
		if from == "local" {
			if err := i.withBackendOverride(ctx, "local-move-init", func() error {
				return i.InitComponent(blueprint, componentID)
			}); err != nil {
				return werror.Wrap(err, "error resetting backend pointer")
			}
		}
		if err := i.withHeldPointers(blueprint, []string{componentID}, func() error {
			if err := i.MigrateComponentState(blueprint, componentID); err != nil {
				return err
			}
			return i.verifyStateCopy(ctx, blueprint, componentID, source, from, to)
		}); err != nil {
			return err
		}
		if from == "local" {
			i.removeMovedState(ctx, componentID)
		}
		return nil
	})
}

// finishComponentMove runs finishMove for one component when its backend pointer names to. Don't call
// it for a kubernetes tier component, whose cluster may not exist yet.
func (i *Provisioner) finishComponentMove(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, componentID, to string) error {
	if to == "local" || to == "none" {
		return nil
	}
	pointer, err := i.TerraformStack.BackendPointerType(componentID)
	if err != nil || pointer != to {
		return err
	}
	return i.finishMove(ctx, blueprint, componentID, to)
}

// finishMove handles a local state file that is left for a component whose backend pointer already
// names the to backend. It removes a file that a verified move left or that matches the to backend. It
// moves the state again when that backend holds none, and only warns when it holds a later version.
// Any other difference is an error, because an apply can create the resources again.
func (i *Provisioner) finishMove(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, componentID, to string) error {
	local, err := i.TerraformStack.LocalStateSnapshot(componentID)
	if err != nil {
		return err
	}
	if local == nil || local.Resources == 0 {
		return nil
	}
	remote, err := i.TerraformStack.StateSnapshot(blueprint, componentID)
	if err != nil {
		return werror.Wrap(err, "error reading the %s state of %s", to, componentID)
	}
	if remote == nil {
		return i.moveComponentState(ctx, blueprint, componentID, "local", to)
	}
	if moved, err := i.TerraformStack.LocalStateMoved(componentID); err != nil || moved {
		if moved {
			i.removeMovedState(ctx, componentID)
		}
		return err
	}
	if remote.Lineage == local.Lineage && remote.Serial > local.Serial {
		presenter.Warn(ctx, fmt.Sprintf("the %s state of %q is newer than its local state file, which an earlier move left. Windsor keeps the local file. Remove the file when the %s state is correct.", to, componentID, to))
		return nil
	}
	if !stateCopyMatches(local, remote) {
		return werror.New(
			fmt.Sprintf("the local terraform state of %s does not match its state in the %s backend (%s; %s)", componentID, to, describeState("local", local), describeState(to, remote)),
			fmt.Sprintf("Windsor applied nothing. To keep the %s state, remove the local state file of %s from .tfstate in the context directory under .windsor. To keep the local state, remove the %s state. Then run windsor apply again.", to, componentID, to),
			nil,
		)
	}
	if i.removeMovedState(ctx, componentID) {
		presenter.Message(ctx, fmt.Sprintf("Removed the local terraform state of %s, which the %s backend already holds", componentID, to))
	}
	return nil
}

// removeMovedState removes the local state file of a component after a verified move, and reports
// whether the file is gone. A failure gives a warning. It also marks the file as moved, so a later
// finishMove doesn't compare it with a remote state that has changed since.
func (i *Provisioner) removeMovedState(ctx context.Context, componentID string) bool {
	err := i.RemoveLocalState(componentID)
	if err == nil {
		return true
	}
	presenter.Warn(ctx, fmt.Sprintf("failed to remove local state file for %q after the move: %v", componentID, err))
	if err := i.TerraformStack.MarkLocalStateMoved(componentID); err != nil {
		presenter.Warn(ctx, fmt.Sprintf("remove the local state file of %q before the next apply: %v", componentID, err))
	}
	return false
}

// verifyStateCopy reads the state of the component in the to backend and returns an error when it
// does not match source, as stateCopyMatches describes. The error gives the lineage, the serial, and
// the resource count of both states, and says when a state is empty. It names the from backend, which
// still holds the state.
func (i *Provisioner) verifyStateCopy(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, componentID string, source *terraforminfra.StateSnapshot, from, to string) error {
	copied, err := i.stateSnapshotIn(ctx, blueprint, componentID, to)
	if err != nil {
		return werror.Wrap(err, "error reading the %s state of %s after the move", to, componentID)
	}
	return stateCopyError(componentID, source, copied, from, to)
}

// stateSnapshotIn reads the state of the component in the backend type. It reads the local state file
// for local. For another type, it runs terraform state pull with that backend type set.
func (i *Provisioner) stateSnapshotIn(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, componentID, backendType string) (*terraforminfra.StateSnapshot, error) {
	if backendType == "local" {
		return i.TerraformStack.LocalStateSnapshot(componentID)
	}
	var snapshot *terraforminfra.StateSnapshot
	err := i.withBackendType(ctx, backendType, "state read", func() error {
		var err error
		snapshot, err = i.TerraformStack.StateSnapshot(blueprint, componentID)
		return err
	})
	return snapshot, err
}

// planInStateBackend runs fn once for each run of consecutive components that plan against the same
// backend. A component with a pending move plans against the backend that holds its state, so the
// plan shows the changes that apply makes after the move. Each call gets a copy of the blueprint
// with only the components of its run. A run that reads the kubernetes backend returns an error when
// Windsor cannot reach the cluster.
func (i *Provisioner) planInStateBackend(blueprint *blueprintv1alpha1.Blueprint, fn func(*blueprintv1alpha1.Blueprint) error) error {
	to := i.configuredBackendType()
	type run struct {
		backend    string
		components []blueprintv1alpha1.TerraformComponent
	}
	var runs []run
	for _, c := range blueprint.TerraformComponents {
		backend := ""
		if c.Enabled == nil || c.Enabled.IsEnabled() {
			from, err := i.pendingMoveSource(c.GetID(), to)
			if err != nil {
				return err
			}
			backend = from
		} else if len(runs) > 0 {
			backend = runs[len(runs)-1].backend
		}
		if len(runs) == 0 || runs[len(runs)-1].backend != backend {
			runs = append(runs, run{backend: backend})
		}
		runs[len(runs)-1].components = append(runs[len(runs)-1].components, c)
	}
	if len(runs) <= 1 && (len(runs) == 0 || runs[0].backend == "") {
		return fn(blueprint)
	}
	for _, r := range runs {
		subset := *blueprint
		subset.TerraformComponents = r.components
		if r.backend == "" {
			if err := fn(&subset); err != nil {
				return err
			}
			continue
		}
		if r.backend == "kubernetes" && !i.clusterReachable() {
			return unreachableMoveError(r.backend, to)
		}
		if err := i.withBackendType(context.Background(), r.backend, "plan", func() error {
			return fn(&subset)
		}); err != nil {
			return err
		}
	}
	return nil
}

// planComponentInStateBackend runs fn for one component, against the backend that holds its state
// when the component has a pending move, as planInStateBackend describes.
func (i *Provisioner) planComponentInStateBackend(componentID string, fn func() error) error {
	to := i.configuredBackendType()
	from, err := i.pendingMoveSource(componentID, to)
	if err != nil {
		return err
	}
	if from == "" {
		return fn()
	}
	if from == "kubernetes" && !i.clusterReachable() {
		return unreachableMoveError(from, to)
	}
	return i.withBackendType(context.Background(), from, "plan", fn)
}

// =============================================================================
// Helpers
// =============================================================================

// stateCopyMatches reports whether copied is a full copy of source. The resource count must match. A
// copy with the same lineage and a serial no lower than the source matches. Any other copy must have
// the same content digest. Terraform leaves the destination unchanged, with its own serial and
// lineage, when the destination already holds the same content. Terraform gives a copy a new lineage
// and serial 1 when the destination holds no state object, as the s3 backend does for a new key.
func stateCopyMatches(source, copied *terraforminfra.StateSnapshot) bool {
	if source == nil || copied == nil || copied.Resources != source.Resources {
		return false
	}
	if copied.Lineage == source.Lineage && copied.Serial >= source.Serial {
		return true
	}
	return source.Digest != "" && copied.Digest == source.Digest
}

// shortCopy reports whether copied is the same version of the state as source with fewer resources. A
// copy with more resources is not one, because a move over it would drop the extra resources.
func shortCopy(source, copied *terraforminfra.StateSnapshot) bool {
	return copied.Lineage == source.Lineage && copied.Serial == source.Serial && copied.Resources < source.Resources
}

// stateCopyError returns an error when copied does not match source, as stateCopyMatches describes.
// The error gives both states, and says that the from location keeps the state.
func stateCopyError(componentID string, source, copied *terraforminfra.StateSnapshot, from, to string) error {
	if stateCopyMatches(source, copied) {
		return nil
	}
	return werror.New(
		fmt.Sprintf("the terraform state of %s at %s does not match its state at %s after the move (%s; %s)", componentID, to, from, describeState(from, source), describeState(to, copied)),
		fmt.Sprintf("Windsor keeps the state at %s. Compare the two states, then run the command again.", from),
		nil,
	)
}

// describeState returns the backend type and the lineage, serial, and resource count of snapshot. It
// returns the backend type and "read back empty" for a nil snapshot.
func describeState(backendType string, snapshot *terraforminfra.StateSnapshot) string {
	if snapshot == nil {
		return fmt.Sprintf("%s: read back empty", backendType)
	}
	return fmt.Sprintf("%s: lineage %s, serial %d, %d resources, content %.8s", backendType, snapshot.Lineage, snapshot.Serial, snapshot.Resources, snapshot.Digest)
}

// moveDestinationCheck reports whether a move with -force-copy can write source over destination.
// It returns true when one of these conditions is true for the destination:
//   - It holds no state.
//   - It has the source lineage and a lower serial.
//   - It has another lineage and no resources.
//   - It has the content of the source.
//
// It also returns true for a short copy of the source, as shortCopy describes. It returns false for
// any other destination with the source lineage and the same or a higher serial. It returns an error
// for every other destination, because the operator must choose one of the two states.
// The error tells the operator to do keep to keep the from state.
func moveDestinationCheck(componentID, from, to, keep string, source, destination *terraforminfra.StateSnapshot) (bool, error) {
	if destination == nil {
		return true, nil
	}
	if destination.Lineage == source.Lineage {
		return destination.Serial < source.Serial || shortCopy(source, destination), nil
	}
	if destination.Resources == 0 || (source.Digest != "" && destination.Digest == source.Digest) {
		return true, nil
	}
	return false, werror.New(
		fmt.Sprintf("the %s state of %s has another lineage than its %s state (%s; %s)", to, componentID, from, describeState(from, source), describeState(to, destination)),
		fmt.Sprintf("Windsor copied nothing. Choose the state to keep and remove the other one. Then run the command again. To keep the %s state, %s.", from, keep),
		nil,
	)
}

// checkLocalDestination returns an error when a local state file blocks a copy of source from the
// kubernetes backend, as moveDestinationCheck describes. A local state with the source lineage and a
// higher serial also blocks the copy, because -force-copy writes the older source over it. namespace
// is the kubernetes namespace that holds source.
func checkLocalDestination(componentID, namespace string, source, destination *terraforminfra.StateSnapshot) error {
	copyState, err := moveDestinationCheck(componentID, "kubernetes", "local", "set terraform.backend.kubernetes.namespace back to "+namespace, source, destination)
	if err != nil || copyState || destination.Serial <= source.Serial {
		return err
	}
	return werror.New(
		fmt.Sprintf("the local state of %s is newer than its kubernetes state (%s; %s)", componentID, describeState("kubernetes", source), describeState("local", destination)),
		"Windsor moved no state. Choose the state to keep and remove the other one. Then run the command again.",
		nil,
	)
}

// backendReadError returns the error for a failed read of the to backend before a state move.
func backendReadError(to, componentID string, err error) error {
	return werror.New(fmt.Sprintf("could not read the %s backend for %q: %v", to, componentID, err), "Check the credentials, the network connection, and the backend storage, then run the command again. Windsor stops because a state move can overwrite valid state.", err)
}

// unreachableMoveError returns the error for a move from the from backend to the to backend that
// needs a cluster Windsor cannot reach.
func unreachableMoveError(from, to string) error {
	return werror.New(
		fmt.Sprintf("Windsor cannot reach the cluster to move terraform state from the %s backend to the %s backend", from, to),
		fmt.Sprintf("Make the cluster reachable, then run the command again. To stop the move, set terraform.backend.type back to %s.", from),
		nil,
	)
}
