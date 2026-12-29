// The apply of an approved plan
// It writes only when the plan still agrees with the input and the cluster, and it deletes only after
// each Kustomization of the input is ready.

package directory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
)

// =============================================================================
// Constants
// =============================================================================

const (
	// requestedAnnotation asks a Flux controller to reconcile an object now.
	requestedAnnotation = "reconcile.fluxcd.io/requestedAt"

	// forcedAnnotation asks helm-controller to try a release again that stopped after its retries.
	forcedAnnotation = "reconcile.fluxcd.io/forceAt"

	// goneLimit is the longest wait for the end of a delete before windsor creates the object again.
	goneLimit = 30 * time.Second

	// replaceGrace is the time that a started replacement gets to finish after the run stops.
	replaceGrace = 10 * time.Second
)

// =============================================================================
// Private Methods
// =============================================================================

// readPlan reads the approved plan. It refuses a plan that is not for this input.
func (e *engine) readPlan() (*outcomev1.Document, *failure) {
	data, failed := readFile("", e.options.PlanFile, true)
	if failed != nil {
		return nil, failed
	}
	approved := &outcomev1.Document{}
	if err := json.Unmarshal(data, approved); err != nil {
		return nil, invalid("The plan file is not valid JSON for this schema.")
	}
	if approved.SchemaVersion != outcomev1.SchemaVersion {
		return nil, invalid(
			"The plan file has the schema version %d, but this version of windsor reads the schema version %d.",
			approved.SchemaVersion,
			outcomev1.SchemaVersion,
		)
	}
	if approved.Command != outcomev1.CommandPlan || approved.Result != outcomev1.ResultSucceeded ||
		approved.Context == nil {
		return nil, invalid("The plan file is not the outcome of a plan that succeeded.")
	}
	if approved.InputDigest != e.request.digest {
		return nil, differs("The input is not the input of the plan.")
	}
	return approved, nil
}

// apply checks the plan, writes the objects, waits for Flux, and then deletes the objects that left
// the input.
func (e *engine) apply(ctx context.Context, approved *outcomev1.Document) *failure {
	s, failed := e.check(ctx, approved)
	if failed != nil {
		return failed
	}
	e.survey = s
	pending, failed := e.writeAll(ctx, s)
	if failed != nil {
		return failed
	}
	if failed := e.wait(ctx, s, pending); failed != nil {
		return failed
	}
	return e.deleteAll(ctx, s)
}

// check makes the plan again from the cluster. It takes the deletes of Flux from the approved plan,
// because it pulls no artifact. It writes nothing.
func (e *engine) check(ctx context.Context, approved *outcomev1.Document) (*survey, *failure) {
	s := &survey{request: e.request, mustRead: true}
	if failed := e.readLayers(ctx, s); failed != nil {
		return nil, failed
	}
	for _, l := range s.layers {
		at := slices.IndexFunc(approved.Kustomizations, func(k outcomev1.Kustomization) bool {
			return k.Name == l.entry.Name && k.Namespace == l.entry.Namespace
		})
		if at < 0 || approved.Kustomizations[at].InventoryDigest != l.entry.InventoryDigest {
			return nil, differs(
				"The objects of the Kustomization %s changed after the plan.",
				l.entry.Name,
			).on(kustomizationKind.object(l.entry.Namespace, l.entry.Name))
		}
		deletes := approved.Kustomizations[at].Deletes
		if deletes.Reason == outcomev1.ReasonBuildFailed && l.entry.Deletes.Status == outcomev1.DeletesKnown {
			l.entry.Deletes = deletes
		}
	}
	if failed := s.takeDeletes(approved); failed != nil {
		return nil, failed
	}

	unknown := map[objectKey]bool{}
	for _, change := range approved.Changes {
		if change.Action == actionUnknown {
			unknown[objectKey{change.Group, change.Kind, change.Namespace, change.Name}] = true
		}
	}
	place := func(p placement, owner *layer) ([]string, *failure) { return e.placeFromPlan(ctx, p, owner, approved) }
	if failed := e.readTargets(ctx, s, place, unknown); failed != nil {
		return nil, failed
	}
	for _, t := range s.targets {
		if t.action == actionUnknown && t.replace {
			return nil, differs(
				"windsor must delete the %s %s/%s to change it, and the plan could not read it. "+
					"Give the plan the right to read it, or delete it.",
				t.kind.kind,
				t.namespace,
				t.name,
			).on(t.kind.object(t.namespace, t.name))
		}
	}
	forced := s.markForce()

	again := &outcomev1.Document{
		SchemaVersion: outcomev1.SchemaVersion,
		Command:       outcomev1.CommandPlan,
		InputDigest:   e.request.digest,
	}
	if err := s.fill(again); err != nil {
		return nil, asFailure(err)
	}
	if again.PlanDigest != approved.PlanDigest {
		return nil, differs("The cluster changed after the plan.")
	}
	e.warnForce(forced)
	for _, l := range s.layers {
		l.entry.Health = &outcomev1.Health{Ready: readyUnknown, Reason: outcomev1.ReasonNotObserved}
	}
	return s, nil
}

// takeDeletes adds the deletes of Flux in the plan to the survey. The deletes of a removed Kustomization
// must be the same as in the cluster. Each other delete must be of a Kustomization in the input.
func (s *survey) takeDeletes(approved *outcomev1.Document) *failure {
	var rest []outcomev1.Change
	for _, change := range approved.Changes {
		if change.By == outcomev1.ByFlux {
			rest = append(rest, change)
		}
	}
	for _, change := range s.flux {
		at := slices.Index(rest, change)
		if at < 0 {
			return differs("The objects of the Kustomization %s changed after the plan.", change.Kustomization)
		}
		rest = slices.Delete(rest, at, at+1)
	}
	for _, change := range rest {
		if !slices.ContainsFunc(s.layers, func(l *layer) bool { return l.entry.Name == change.Kustomization }) {
			return differs("The Kustomization %s changed after the plan.", change.Kustomization)
		}
	}
	s.flux = append(s.flux, rest...)
	return nil
}

// placeFromPlan finds the namespace of a placement that has none in the input. The plan has it when
// windsor writes the object. When the plan has no change for it, the cluster has the object with the
// wanted data.
func (e *engine) placeFromPlan(
	ctx context.Context,
	p placement,
	owner *layer,
	approved *outcomev1.Document,
) ([]string, *failure) {
	taken := map[string]bool{}
	if p.kind == configMapKind {
		if _, found := e.request.fluxConfigMaps()[p.name]; found {
			taken[e.request.input.Context.GitopsNamespace] = true
		}
	}
	for _, other := range e.request.placements() {
		if other.kind == p.kind && other.name == p.name {
			for _, namespace := range other.namespaces {
				taken[namespace] = true
			}
		}
	}
	for _, change := range approved.Changes {
		if change.By == outcomev1.ByFlux && change.Group == "" && change.Kind == namespaceKind.kind &&
			change.Action == actionDelete {
			taken[change.Name] = true
		}
	}
	var found []string
	for _, change := range approved.Changes {
		if change.By != outcomev1.ByWindsor || change.Group != "" || change.Kind != p.kind.kind || change.Name != p.name ||
			taken[change.Namespace] {
			continue
		}
		if change.Action == actionDelete && !change.Recreate {
			taken[change.Namespace] = true
			continue
		}
		found = append(found, change.Namespace)
	}
	if len(found) == 0 {
		var failed *failure
		if found, failed = e.placedNamespaces(ctx, p, taken); failed != nil {
			return nil, failed
		}
		used := namespacesOf(owner.inventoryEntries())
		slices.SortStableFunc(found, func(a, b string) int {
			switch inA, inB := slices.Contains(used, a), slices.Contains(used, b); {
			case inA && !inB:
				return -1
			case inB && !inA:
				return 1
			}
			return strings.Compare(a, b)
		})
		found = found[:min(1, len(found))]
	}
	if len(found) != 1 {
		return nil, differs(
			"The namespace of the %s %s for the Kustomization %s changed after the plan.",
			p.kind.kind,
			p.name,
			p.owner,
		).on(p.kind.object("", p.name))
	}
	return found, nil
}

// placedNamespaces returns each namespace that has the object of a placement with the wanted data.
func (e *engine) placedNamespaces(ctx context.Context, p placement, taken map[string]bool) ([]string, *failure) {
	live, err := e.cluster.list(ctx, p.kind, "", e.selector())
	if err != nil {
		return nil, readFailure(err, p.kind.object("", p.name))
	}
	var found []string
	for i := range live {
		namespace := live[i].GetNamespace()
		if live[i].GetName() != p.name || taken[namespace] {
			continue
		}
		t, err := e.request.placedTarget(p, namespace)
		if err != nil {
			return nil, asFailure(err)
		}
		if t.compare(&live[i]); t.action == "" {
			found = append(found, namespace)
		}
	}
	return found, nil
}

// writeAll writes each object with a change. It writes the placed objects first, so a source can read
// its Secret. It returns the placed objects that wait for a namespace.
func (e *engine) writeAll(ctx context.Context, s *survey) ([]*target, *failure) {
	var placed []*target
	for _, t := range s.targets {
		if t.owner != "" {
			placed = append(placed, t)
		}
	}
	pending, failed := e.place(ctx, placed)
	if failed != nil {
		return nil, failed
	}
	for _, t := range s.targets {
		if t.owner != "" || t.action == "" || t.removed() {
			continue
		}
		if failed := e.writeTarget(ctx, t); failed != nil {
			return nil, failed
		}
	}
	return pending, nil
}

// place writes each placed object in a namespace that exists, and restarts the workloads that use the
// object. It returns the objects without a namespace. On a failure it returns each object that is not done.
func (e *engine) place(ctx context.Context, placed []*target) ([]*target, *failure) {
	var pending []*target
	exists := map[string]bool{}
	for i, t := range placed {
		if t.action != "" && !t.applied {
			found, known := exists[t.namespace]
			if !known {
				namespace, err := e.cluster.get(ctx, namespaceKind, "", t.namespace)
				if err != nil {
					return append(pending, placed[i:]...), readFailure(err, namespaceKind.object("", t.namespace))
				}
				found = namespace != nil && namespace.GetDeletionTimestamp() == nil
				exists[t.namespace] = found
			}
			if !found {
				pending = append(pending, t)
				continue
			}
			if failed := e.writeTarget(ctx, t); failed != nil {
				return append(pending, placed[i:]...), failed
			}
		}
		if failed := e.roll(ctx, t); failed != nil {
			return append(pending, placed[i:]...), failed
		}
	}
	return pending, nil
}

// writeTarget writes one object. When the API server cannot change the live object, it deletes that
// object first. A stop signal does not separate the delete from the create.
func (e *engine) writeTarget(ctx context.Context, t *target) *failure {
	object := t.kind.object(t.namespace, t.name)
	if t.replace {
		if err := ctx.Err(); err != nil {
			return writeFailure(err, object)
		}
		longer, cancel := outlive(ctx, replaceGrace)
		defer cancel()
		ctx = longer
		if err := e.cluster.delete(ctx, t.kind, t.namespace, t.name); err != nil {
			return writeFailure(err, object)
		}
		t.leaving = goneLimit
		defer func() {
			if !t.applied {
				e.warn("windsor deleted the %s %s/%s and did not create it again.", t.kind.kind, t.namespace, t.name)
			}
		}()
	}
	if t.leaving > 0 {
		gone, err := e.waitGone(ctx, t, t.leaving)
		if err != nil {
			return readFailure(err, object)
		}
		if !gone {
			return fail(
				outcomev1.ClassWriteRefused,
				"The API server did not remove the %s %s/%s in %s, so windsor cannot create it again.",
				t.kind.kind,
				t.namespace,
				t.name,
				t.leaving,
			).on(object)
		}
	}
	written, err := e.cluster.apply(ctx, t.kind, t.ready())
	t.applied = err == nil
	if err == nil && (t.kind == secretKind || t.kind == configMapKind) {
		if extra := extraData(written, t.desired); len(extra) > 0 {
			err = e.cluster.patch(ctx, t.kind, t.namespace, t.name, map[string]any{"data": extra})
		}
	}
	if err != nil {
		return writeFailure(err, object)
	}
	e.progress("Wrote the %s %s/%s.", t.kind.kind, t.namespace, t.name)
	return nil
}

// roll restarts the workloads that use a placed object with other data. A workload that has the data is
// left alone.
func (e *engine) roll(ctx context.Context, t *target) *failure {
	roller := kubernetes.NewWorkloadRoller(e.cluster.client)
	restart := roller.RollWorkloadsForSecret
	if t.kind == configMapKind {
		restart = roller.RollWorkloadsForConfigMap
	}
	_, err := await(ctx, e.cluster.grace, func() (struct{}, error) {
		return struct{}{}, restart(ctx, t.namespace, t.name, kubernetes.DataDigest(t.data))
	})
	if err == nil {
		return nil
	}
	failed := writeFailure(err, t.kind.object(t.namespace, t.name))
	if failed.class != outcomev1.ClassStopped {
		failed.message = fmt.Sprintf(
			"windsor cannot restart the workloads that use the %s %s/%s: %s",
			t.kind.kind,
			t.namespace,
			t.name,
			oneLine(err),
		)
	}
	return failed
}

// requestReconcile asks Flux to reconcile now. When nothing changed, it asks only for the Kustomizations
// that are not ready. It also starts each failed Helm release of the input again.
func (e *engine) requestReconcile(ctx context.Context, s *survey) *failure {
	if failed := e.observe(ctx, s); failed != nil {
		return failed
	}
	changed := slices.ContainsFunc(s.targets, func(t *target) bool { return t.action != "" })
	stamp := e.now().UTC().Format(time.RFC3339Nano)
	annotate := func(kind resourceKind, namespace, name string, annotations map[string]any) error {
		return e.cluster.patch(
			ctx,
			kind,
			namespace,
			name,
			map[string]any{"metadata": map[string]any{"annotations": annotations}},
		)
	}
	var layers []*layer
	sources := map[string]bool{}
	for _, l := range s.layers {
		if changed || l.entry.Health.Ready != readyTrue {
			layers = append(layers, l)
			sources[l.wanted.Source] = true
		}
	}
	for _, source := range e.request.sources {
		if !sources[source.Name] {
			continue
		}
		kind, namespace := sourceKind(source), e.request.input.Context.GitopsNamespace
		if err := annotate(kind, namespace, source.Name, map[string]any{requestedAnnotation: stamp}); err != nil {
			return writeFailure(err, kind.object(namespace, source.Name))
		}
	}
	for _, l := range layers {
		if err := annotate(
			kustomizationKind,
			l.flux.Namespace,
			l.flux.Name,
			map[string]any{requestedAnnotation: stamp},
		); err != nil {
			return writeFailure(err, kustomizationKind.object(l.flux.Namespace, l.flux.Name))
		}
		l.requested = stamp
	}
	for _, l := range layers {
		for _, entry := range l.inventoryEntries() {
			if entry.Group != helmReleaseKind.group || entry.Kind != helmReleaseKind.kind {
				continue
			}
			release, err := e.cluster.get(ctx, helmReleaseKind, entry.Namespace, entry.Name)
			if err != nil || release == nil || readyCondition(release).Ready != readyFalse {
				continue
			}
			if err := annotate(
				helmReleaseKind,
				entry.Namespace,
				entry.Name,
				map[string]any{requestedAnnotation: stamp, forcedAnnotation: stamp},
			); err != nil {
				e.warn("windsor cannot start the HelmRelease %s/%s again: %s", entry.Namespace, entry.Name, oneLine(err))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return asFailure(err)
	}
	return nil
}

// deleteAll deletes the objects that left the input. It deletes the Kustomizations first, each one before
// the Kustomizations that it depends on, so Flux can delete their objects. When it keeps a Kustomization,
// it also keeps the other objects, because that Kustomization or its workloads can use them.
func (e *engine) deleteAll(ctx context.Context, s *survey) *failure {
	kept := ""
	for _, l := range deleteOrder(s.removed) {
		if l.target == nil {
			continue
		}
		if failed := e.deleteTarget(ctx, l.target); failed != nil {
			return failed
		}
		if !l.target.applied {
			kept = l.target.name
			continue
		}
		limit := deleteLimit(l.live)
		gone, err := e.waitGone(ctx, l.target, limit)
		if err != nil {
			return readFailure(err, kustomizationKind.object(l.target.namespace, l.target.name))
		}
		if !gone {
			e.warn(
				"Flux did not finish the delete of the Kustomization %s in %s. The delete continues in the cluster.",
				l.target.name,
				limit,
			)
		}
	}
	for _, t := range s.targets {
		if t.removed() && t.action == actionUnknown {
			e.warn("windsor keeps the %s %s/%s, because the plan could not read it.", t.kind.kind, t.namespace, t.name)
			continue
		}
		if t.removed() && t.kind != kustomizationKind {
			if kept != "" {
				e.warn(
					"windsor keeps the %s %s/%s, because the Kustomization %s stays and can use it.",
					t.kind.kind,
					t.namespace,
					t.name,
					kept,
				)
				continue
			}
			if failed := e.deleteTarget(ctx, t); failed != nil {
				return failed
			}
		}
	}
	return nil
}

// deleteTarget deletes one object that left the input. It keeps an object that a Flux Kustomization
// deploys since the plan. Flux deletes the objects of a Kustomization only when it is not suspended.
func (e *engine) deleteTarget(ctx context.Context, t *target) *failure {
	object := t.kind.object(t.namespace, t.name)
	live, err := e.cluster.get(ctx, t.kind, t.namespace, t.name)
	if err != nil {
		return readFailure(err, object)
	}
	if live != nil && live.GetLabels()[fluxOwnerLabel] != "" {
		e.warn("windsor keeps the %s %s/%s, because Flux deploys it now.", t.kind.kind, t.namespace, t.name)
		return nil
	}
	if live != nil && t.kind == kustomizationKind {
		if grew(t.live, live) {
			e.warn("windsor keeps the Kustomization %s, because it has objects that the plan does not show.", t.name)
			return nil
		}
		if suspended, _, _ := unstructured.NestedBool(live.Object, "spec", "suspend"); suspended {
			err := e.cluster.patch(ctx, t.kind, t.namespace, t.name, map[string]any{"spec": map[string]any{"suspend": false}})
			if err != nil && !apierrors.IsNotFound(err) {
				return writeFailure(err, object)
			}
		}
	}
	if err := e.cluster.delete(ctx, t.kind, t.namespace, t.name); err != nil {
		return writeFailure(err, object)
	}
	t.applied = true
	e.progress("Deleted the %s %s/%s.", t.kind.kind, t.namespace, t.name)
	return nil
}

// waitGone waits until an object is not in the cluster. It returns false at the limit.
func (e *engine) waitGone(ctx context.Context, t *target, limit time.Duration) (bool, error) {
	wait := min(e.poll, time.Second)
	for end := e.now().Add(limit); ; {
		live, err := e.cluster.get(ctx, t.kind, t.namespace, t.name)
		if err != nil && !isUnavailable(err) {
			return false, err
		}
		if err == nil && live == nil {
			return true, nil
		}
		if e.now().After(end) {
			return false, err
		}
		if err := pause(ctx, wait); err != nil {
			return false, err
		}
	}
}

// removed reports whether the object left the input.
func (t *target) removed() bool {
	return t.desired == nil
}

// =============================================================================
// Helpers
// =============================================================================

// differs returns the failure of a plan that does not agree with the input or the cluster.
func differs(format string, args ...any) *failure {
	return fail(outcomev1.ClassPlanDiffers, format, args...)
}

// extraData returns a merge patch that removes the data keys that desired does not have. A server-side
// apply keeps a key that another writer owns.
func extraData(written, desired *unstructured.Unstructured) map[string]any {
	if written == nil {
		return nil
	}
	extra := map[string]any{}
	live, _, _ := unstructured.NestedMap(written.Object, "data")
	wanted, _, _ := unstructured.NestedMap(desired.Object, "data")
	for key := range live {
		if _, found := wanted[key]; !found {
			extra[key] = nil
		}
	}
	return extra
}

// deleteOrder sorts removed Kustomizations so each one is before the ones that it depends on.
func deleteOrder(layers []*layer) []*layer {
	needs := func(l, other *layer) bool {
		dependencies, _, _ := unstructured.NestedSlice(l.live.Object, "spec", "dependsOn")
		return slices.ContainsFunc(dependencies, func(item any) bool {
			fields, _ := item.(map[string]any)
			namespace, _ := fields["namespace"].(string)
			return fields["name"] == other.live.GetName() &&
				firstText(namespace, l.live.GetNamespace()) == other.live.GetNamespace()
		})
	}
	rest := slices.Clone(layers)
	var ordered []*layer
	for len(rest) > 0 {
		at := slices.IndexFunc(rest, func(l *layer) bool {
			return !slices.ContainsFunc(rest, func(other *layer) bool { return other != l && needs(other, l) })
		})
		at = max(at, 0)
		ordered = append(ordered, rest[at])
		rest = slices.Delete(rest, at, at+1)
	}
	return ordered
}

// grew reports that the delete of a Kustomization now deletes more than its state in the plan shows.
func grew(planned, live *unstructured.Unstructured) bool {
	if !deletesObjects(live) {
		return false
	}
	before, known := inventory(planned)
	if !known {
		return false
	}
	now, _ := inventory(live)
	return !deletesObjects(planned) && len(now) > 0 ||
		slices.ContainsFunc(now, func(id string) bool { return !slices.Contains(before, id) })
}

// outlive returns a context that ends after ctx ends and the grace time passes.
func outlive(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(grace, cancel) })
	return longer, func() {
		stop()
		cancel()
	}
}

// deleteLimit returns the longest wait for the delete of a Kustomization. The object keeps the limit of
// the input that wrote it.
func deleteLimit(live *unstructured.Unstructured) time.Duration {
	timeout, _, _ := unstructured.NestedString(live.Object, "spec", "timeout")
	for _, text := range []string{live.GetAnnotations()[deleteTimeoutAnnotation], timeout} {
		if limit, err := time.ParseDuration(strings.TrimSpace(text)); err == nil && limit > 0 {
			return limit
		}
	}
	return constants.DefaultFluxKustomizationTimeout
}
