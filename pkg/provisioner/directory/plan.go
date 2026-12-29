// The plan of a run
// It compares the input with the cluster, and lists the changes of windsor and the deletes of Flux.

package directory

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
)

// =============================================================================
// Constants
// =============================================================================

const (
	actionCreate  = outcomev1.ActionCreate
	actionChange  = outcomev1.ActionChange
	actionDelete  = outcomev1.ActionDelete
	actionUnknown = outcomev1.ActionUnknown
)

// =============================================================================
// Types
// =============================================================================

// objectKey identifies an object in the cluster.
type objectKey struct {
	group, kind, namespace, name string
}

// layer is a Kustomization of the input or of the cluster.
type layer struct {
	wanted *blueprintv1alpha1.Kustomization
	flux   *kustomizev1.Kustomization
	live   *unstructured.Unstructured
	target *target

	// requested is the time of the reconcile request of this run.
	requested string

	// built has the objects of the build. It is nil when windsor did not build the Kustomization.
	built []kubernetes.InventoryEntry
	entry outcomev1.Kustomization
}

// survey is the comparison of the input with the cluster. An apply sets mustRead, because it compares
// each object before it writes. The kept objects left the input, but a Flux Kustomization deploys or
// uses them.
type survey struct {
	request  *request
	mustRead bool
	kept     []*unstructured.Unstructured
	targets  []*target
	layers   []*layer
	removed  []*layer
	flux     []outcomev1.Change
	orphans  []outcomev1.ObjectName
}

// placer returns the namespaces of a placement that has none in the input.
type placer func(p placement, owner *layer) ([]string, *failure)

// =============================================================================
// Private Methods
// =============================================================================

// plan makes the complete plan. It pulls each OCI source, and builds each Kustomization that has one.
func (e *engine) plan(ctx context.Context) (*survey, *failure) {
	s := &survey{request: e.request}
	if failed := e.readLayers(ctx, s); failed != nil {
		return nil, failed
	}
	if failed := e.buildLayers(ctx, s); failed != nil {
		return nil, failed
	}
	for _, l := range s.layers {
		s.flux = append(s.flux, l.fluxDeletes()...)
	}
	if failed := e.readTargets(ctx, s, placeFromBuild, nil); failed != nil {
		return nil, failed
	}
	e.warnForce(s.markForce())
	return s, nil
}

// readLayers reads the Kustomizations of the input, and finds the ones of the context that left it.
func (e *engine) readLayers(ctx context.Context, s *survey) *failure {
	wanted := map[objectKey]bool{}
	for i := range e.request.kustomizations {
		k := &e.request.kustomizations[i]
		flux := e.request.flux(k)
		live, err := e.cluster.get(ctx, kustomizationKind, flux.Namespace, flux.Name)
		if err != nil {
			return readFailure(err, kustomizationKind.object(flux.Namespace, flux.Name))
		}
		if live != nil && live.GetDeletionTimestamp() != nil {
			live = nil
		}
		l := &layer{
			wanted: k,
			flux:   flux,
			live:   live,
			entry:  outcomev1.Kustomization{Name: flux.Name, Namespace: flux.Namespace},
		}
		l.entry.Deletes.Status = outcomev1.DeletesKnown
		if live != nil {
			ids, found := inventory(live)
			if !found {
				l.entry.Deletes = outcomev1.Deletes{Status: outcomev1.DeletesUnknown, Reason: outcomev1.ReasonInventoryMissing}
			} else {
				digest, err := outcomev1.InventoryDigest(ids)
				if err != nil {
					return asFailure(err)
				}
				l.entry.InventoryDigest = digest
			}
		}
		if flux.Spec.SourceRef.Kind == gitKind.kind {
			l.entry.Deletes = outcomev1.Deletes{Status: outcomev1.DeletesNotChecked, Reason: outcomev1.ReasonGitSource}
			l.entry.InventoryDigest = ""
		}
		s.layers = append(s.layers, l)
		wanted[objectKey{kustomizationKind.group, kustomizationKind.kind, flux.Namespace, flux.Name}] = true
	}

	found, err := e.cluster.list(ctx, kustomizationKind, "", e.selector())
	if err != nil {
		return readFailure(err, kustomizationKind.object("", "of the context"))
	}
	slices.SortFunc(found, func(a, b unstructured.Unstructured) int {
		return cmp.Or(cmp.Compare(a.GetName(), b.GetName()), cmp.Compare(a.GetNamespace(), b.GetNamespace()))
	})
	for i := range found {
		live := &found[i]
		if wanted[objectKey{kustomizationKind.group, kustomizationKind.kind, live.GetNamespace(), live.GetName()}] {
			continue
		}
		if live.GetLabels()[fluxOwnerLabel] != "" {
			s.kept = append(s.kept, live)
			continue
		}
		if !e.request.input.Prune {
			s.orphans = append(s.orphans, outcomev1.ObjectName{Namespace: live.GetNamespace(), Name: live.GetName()})
			continue
		}
		l, err := removedLayer(live)
		if err != nil {
			return asFailure(err)
		}
		s.removed = append(s.removed, l)
		s.flux = append(s.flux, l.fluxDeletes()...)
	}
	return nil
}

// buildLayers pulls each OCI source and builds its Kustomizations.
func (e *engine) buildLayers(ctx context.Context, s *survey) *failure {
	work, err := os.MkdirTemp("", "windsor-plan-")
	if err != nil {
		return asFailure(err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	if work, err = filepath.EvalSymlinks(work); err != nil {
		return asFailure(err)
	}

	roots, broken := map[string]string{}, map[string]error{}
	for _, source := range e.request.sources {
		if !isOCI(source) {
			continue
		}
		e.progress("Pulling the source %s", source.Name)
		dir := filepath.Join(work, source.Name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return asFailure(err)
		}
		if failed := e.pull(ctx, source, dir); failed != nil {
			if !errors.Is(failed.cause, errArtifact) {
				return failed
			}
			broken[source.Name] = failed.cause
		}
		roots[source.Name] = dir
	}
	for _, l := range s.layers {
		if err := ctx.Err(); err != nil {
			return asFailure(err)
		}
		root, pulled := roots[l.wanted.Source]
		if !pulled {
			continue
		}
		e.progress("Building the Kustomization %s", l.flux.Name)
		err := broken[l.wanted.Source]
		if err == nil {
			l.built, err = buildObjects(ctx, root, l.flux, e.request.variables(l.flux))
		}
		if err != nil {
			l.built = nil
			e.warn("The Kustomization %s does not build, so its deletes are unknown: %s", l.flux.Name, oneLine(err))
			if l.entry.Deletes.Status == outcomev1.DeletesKnown {
				l.entry.Deletes = outcomev1.Deletes{Status: outcomev1.DeletesUnknown, Reason: outcomev1.ReasonBuildFailed}
			}
		}
	}
	return nil
}

// pull reads the credentials of a source and pulls its artifact.
func (e *engine) pull(ctx context.Context, source blueprintv1alpha1.Source, dir string) *failure {
	reference, err := artifactReference(source.Url, source.Digest)
	if err != nil {
		return invalid("The URL of the OCI source %s is not valid.", source.Name)
	}
	auth, failed := e.registryLogin(ctx, source, reference.Repository)
	if failed != nil {
		return failed
	}
	if err := pullArtifact(ctx, reference, auth, dir); err != nil {
		if errors.Is(err, errArtifact) {
			failed := fail(outcomev1.ClassInternal, "%s", oneLine(err))
			failed.cause = err
			return failed
		}
		return registryFailure(err, source.Name)
	}
	if err := removeIgnored(dir); err != nil {
		return asFailure(err)
	}
	return nil
}

// registryLogin returns the login of a source. It reads the Secret from the cluster when the input does not
// place it in the Flux namespace.
func (e *engine) registryLogin(
	ctx context.Context,
	source blueprintv1alpha1.Source,
	repository name.Repository,
) (*authn.AuthConfig, *failure) {
	if source.SecretName == "" {
		return nil, nil
	}
	namespace := e.request.input.Context.GitopsNamespace
	object := secretKind.object(namespace, source.SecretName)
	login, found := e.request.login(source.SecretName)
	if !found {
		secret, err := e.cluster.get(ctx, secretKind, namespace, source.SecretName)
		if err != nil {
			return nil, readFailure(err, object)
		}
		if secret == nil {
			return nil, fail(
				outcomev1.ClassRegistryDenied,
				"The source %s uses the Secret %s/%s, which is not in the cluster.",
				source.Name,
				namespace,
				source.SecretName,
			).on(object)
		}
		login = secretValue(secret, dockerConfigKey)
	}
	config, err := readDockerConfig(login, e.mask)
	if err != nil {
		return nil, fail(
			outcomev1.ClassRegistryDenied,
			"The Secret %s/%s of the source %s is not valid: %s",
			namespace,
			source.SecretName,
			source.Name,
			oneLine(err),
		).on(object)
	}
	return config.authFor(repository), nil
}

// readTargets compares each object of windsor with the cluster. It keeps the action unknown for each
// object in unknown.
func (e *engine) readTargets(ctx context.Context, s *survey, place placer, unknown map[objectKey]bool) *failure {
	targets, err := e.request.baseTargets()
	if err != nil {
		return asFailure(err)
	}
	for _, p := range e.request.placements() {
		namespaces := p.namespaces
		if len(namespaces) == 0 {
			owner := s.layers[slices.IndexFunc(s.layers, func(l *layer) bool { return l.flux.Name == p.owner })]
			var failed *failure
			if namespaces, failed = place(p, owner); failed != nil {
				return failed
			}
		}
		for _, namespace := range slices.Compact(slices.Sorted(slices.Values(namespaces))) {
			t, err := e.request.placedTarget(p, namespace)
			if err != nil {
				return invalid("The data of the %s %s for the Kustomization %s is not valid.", p.kind.kind, p.name, p.owner)
			}
			targets = append(targets, t)
		}
	}

	wanted := map[objectKey]bool{}
	for _, t := range targets {
		if wanted[t.key()] {
			return invalid("The input makes the %s %s/%s two times.", t.kind.kind, t.namespace, t.name)
		}
		wanted[t.key()] = true
		if failed := e.compareTarget(ctx, s, t, unknown[t.key()]); failed != nil {
			return failed
		}
	}
	s.targets = targets
	if e.request.input.Prune {
		return e.readRemoved(ctx, s, wanted, unknown)
	}
	return nil
}

// compareTarget reads one wanted object and sets its action. A plan sets the action unknown when it has no
// right to read the object. An apply fails, because the object can belong to another writer.
func (e *engine) compareTarget(ctx context.Context, s *survey, t *target, unknown bool) *failure {
	object := t.kind.object(t.namespace, t.name)
	live, err := e.cluster.get(ctx, t.kind, t.namespace, t.name)
	if apierrors.IsForbidden(err) && t.kind != kustomizationKind && !s.mustRead {
		live, err, unknown = nil, nil, true
	}
	if err != nil {
		return readFailure(err, object)
	}
	if live != nil && live.GetDeletionTimestamp() != nil {
		t.leaving, live = goneLimit, nil
	}
	if live != nil && t.owner != "" && !owned(live) {
		return invalid("The %s %s/%s exists, and windsor did not create it.", t.kind.kind, t.namespace, t.name).on(object)
	}
	t.compare(live)
	if unknown {
		t.action, t.recreate = actionUnknown, false
	}
	if t.kind == kustomizationKind {
		for _, l := range s.layers {
			if l.flux.Name == t.name && l.flux.Namespace == t.namespace {
				l.target = t
			}
		}
	}
	return nil
}

// readRemoved finds the objects of windsor that left the input. It finds a Secret only by its name in
// previousSecrets. It leaves out each object that a Flux Kustomization deploys now, and each object that
// such a Kustomization or its source uses.
func (e *engine) readRemoved(ctx context.Context, s *survey, wanted, unknown map[objectKey]bool) *failure {
	add := func(kind resourceKind, live *unstructured.Unstructured) *target {
		t := &target{kind: kind, namespace: live.GetNamespace(), name: live.GetName(), live: live, action: actionDelete}
		if wanted[t.key()] || live.GetLabels()[fluxOwnerLabel] != "" {
			return nil
		}
		if slices.ContainsFunc(s.kept, func(user *unstructured.Unstructured) bool { return uses(user, t) }) {
			s.kept = append(s.kept, live)
			return nil
		}
		wanted[t.key()] = true
		s.targets = append(s.targets, t)
		return t
	}
	for _, l := range s.removed {
		l.target = add(kustomizationKind, l.live)
	}
	for _, kind := range []resourceKind{configMapKind, ociKind, gitKind} {
		found, err := e.cluster.list(ctx, kind, "", e.selector())
		if err != nil {
			return readFailure(err, kind.object("", "of the context"))
		}
		for i := range found {
			labels := found[i].GetLabels()
			if labels[writtenByLabel] == writtenByValue ||
				(kind == configMapKind && labels[kubernetes.ConfigMapOwnerLabel] != "") {
				add(kind, &found[i])
			}
		}
	}
	for _, previous := range e.request.input.PreviousSecrets {
		t := &target{kind: secretKind, namespace: previous.Namespace, name: previous.Name, action: actionUnknown}
		if wanted[t.key()] {
			continue
		}
		live, err := e.cluster.get(ctx, secretKind, previous.Namespace, previous.Name)
		switch {
		case unknown[t.key()], apierrors.IsForbidden(err):
			wanted[t.key()] = true
			s.targets = append(s.targets, t)
		case err != nil:
			return readFailure(err, secretKind.object(previous.Namespace, previous.Name))
		case live != nil && (!owned(live) || live.GetLabels()[contextIDLabel] != e.request.input.Context.ID):
			e.warn("windsor keeps the Secret %s/%s, because windsor did not create it.", previous.Namespace, previous.Name)
		case live != nil:
			add(secretKind, live)
		}
	}
	return nil
}

// selector returns the label selector of the context.
func (e *engine) selector() string {
	return contextIDLabel + "=" + e.request.input.Context.ID
}

// fill copies the plan fields into the document. Only an apply has the result of each write.
func (s *survey) fill(document *outcomev1.Document) error {
	document.Changes = s.changes(document.Command == outcomev1.CommandApply)
	counts := outcomev1.CountChanges(document.Changes)
	document.Counts = &counts
	document.Kustomizations = s.kustomizations()
	document.Orphans = append([]outcomev1.ObjectName{}, s.orphans...)
	digest, err := outcomev1.PlanDigest(document)
	document.PlanDigest = digest
	return err
}

// changes returns the sorted changes of windsor and Flux.
func (s *survey) changes(applies bool) []outcomev1.Change {
	changes := append([]outcomev1.Change{}, s.flux...)
	for _, t := range s.targets {
		if t.action != "" {
			change := t.change()
			if applies {
				change.Applied = &t.applied
			}
			changes = append(changes, change)
		}
	}
	outcomev1.SortChanges(changes)
	return changes
}

// kustomizations returns the entries in the order of the input, and then the removed ones.
func (s *survey) kustomizations() []outcomev1.Kustomization {
	entries := []outcomev1.Kustomization{}
	for _, l := range slices.Concat(s.layers, s.removed) {
		entries = append(entries, l.entry)
	}
	return entries
}

// markForce marks each Kustomization that Flux applies with force in this run, and returns their names.
func (s *survey) markForce() []string {
	var names []string
	changed := map[string]bool{}
	for _, t := range s.targets {
		if t.action != "" && (t.kind == ociKind || t.kind == gitKind) {
			changed[t.name] = true
		}
	}
	for _, l := range s.layers {
		if l.flux.Spec.Force && (changed[l.wanted.Source] || (l.target != nil && l.target.action != "")) {
			l.entry.Force = true
			names = append(names, l.flux.Name)
		}
	}
	return names
}

// change returns the entry of the target, without the result of the write.
func (t *target) change() outcomev1.Change {
	return outcomev1.Change{
		Action:    t.action,
		By:        outcomev1.ByWindsor,
		Group:     t.kind.group,
		Kind:      t.kind.kind,
		Namespace: t.namespace,
		Name:      t.name,
		Recreate:  t.recreate,
		Cascades:  t.action == actionDelete && outcomev1.CascadesOnDelete(outcomev1.ByWindsor, t.kind.group, t.kind.kind),
	}
}

// fluxDeletes returns the objects that Flux deletes from the inventory. For a Kustomization in the input,
// it is each object that the build does not have. For a removed one, it is each object.
func (l *layer) fluxDeletes() []outcomev1.Change {
	if l.live == nil || l.entry.Deletes.Status != outcomev1.DeletesKnown {
		return nil
	}
	if l.wanted != nil && !l.flux.Spec.Prune {
		return nil
	}
	if l.wanted == nil && !deletesObjects(l.live) {
		return nil
	}
	var changes []outcomev1.Change
	ids, _ := inventory(l.live)
	for _, id := range ids {
		entry, ok := kubernetes.DecodeInventoryID(id)
		if !ok || (l.wanted != nil && isBuilt(l.built, entry)) {
			continue
		}
		changes = append(changes, outcomev1.Change{
			Action:        actionDelete,
			By:            outcomev1.ByFlux,
			Group:         entry.Group,
			Kind:          entry.Kind,
			Namespace:     entry.Namespace,
			Name:          entry.Name,
			Kustomization: l.entry.Name,
			Cascades:      outcomev1.CascadesOnDelete(outcomev1.ByFlux, entry.Group, entry.Kind),
		})
	}
	return changes
}

// =============================================================================
// Helpers
// =============================================================================

// removedLayer returns the layer of a Kustomization that left the input.
func removedLayer(live *unstructured.Unstructured) (*layer, error) {
	l := &layer{live: live, entry: outcomev1.Kustomization{Name: live.GetName(), Namespace: live.GetNamespace()}}
	ids, found := inventory(live)
	if !found {
		l.entry.Deletes = outcomev1.Deletes{Status: outcomev1.DeletesUnknown, Reason: outcomev1.ReasonInventoryMissing}
		return l, nil
	}
	digest, err := outcomev1.InventoryDigest(ids)
	l.entry.Deletes.Status, l.entry.InventoryDigest = outcomev1.DeletesKnown, digest
	return l, err
}

// uses reports whether a Kustomization or a source reads the object of the target. Flux gives each
// reference to a Secret a name that ends in secretRef.
func uses(user *unstructured.Unstructured, t *target) bool {
	matches := func(kind string, reference any) bool {
		fields, _ := reference.(map[string]any)
		name, _ := fields["name"].(string)
		namespace, _ := fields["namespace"].(string)
		return kind == t.kind.kind && name == t.name && firstText(namespace, user.GetNamespace()) == t.namespace
	}
	spec, _, _ := unstructured.NestedMap(user.Object, "spec")
	source, _, _ := unstructured.NestedMap(spec, "sourceRef")
	kind, _ := source["kind"].(string)
	if matches(kind, source) {
		return true
	}
	values, _, _ := unstructured.NestedSlice(spec, "postBuild", "substituteFrom")
	for _, value := range values {
		fields, _ := value.(map[string]any)
		if kind, _ := fields["kind"].(string); matches(kind, value) {
			return true
		}
	}
	for _, fields := range []any{spec, spec["decryption"], spec["kubeConfig"]} {
		references, _ := fields.(map[string]any)
		for key, reference := range references {
			if strings.HasSuffix(strings.ToLower(key), "secretref") && matches(secretKind.kind, reference) {
				return true
			}
		}
	}
	return false
}

// inventory returns the object IDs that Flux recorded, and whether Flux recorded an inventory.
func inventory(live *unstructured.Unstructured) ([]string, bool) {
	status, _, _ := unstructured.NestedMap(live.Object, "status")
	recorded, ok := status["inventory"].(map[string]any)
	if !ok {
		return nil, false
	}
	entries, _ := recorded["entries"].([]any)
	ids := []string{}
	for _, entry := range entries {
		if fields, ok := entry.(map[string]any); ok {
			if id, ok := fields["id"].(string); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids, true
}

// deletesObjects reports whether Flux deletes the objects of a Kustomization when windsor deletes it.
// The deletion policy decides, and MirrorPrune is its default.
func deletesObjects(live *unstructured.Unstructured) bool {
	policy, _, _ := unstructured.NestedString(live.Object, "spec", "deletionPolicy")
	switch policy {
	case "Orphan":
		return false
	case "Delete", "WaitForTermination":
		return true
	}
	prune, _, _ := unstructured.NestedBool(live.Object, "spec", "prune")
	return prune
}

// isBuilt reports whether a build has an object of the inventory. A built object can have a namespace
// that the API server ignores, or none where the API server uses "default".
func isBuilt(built []kubernetes.InventoryEntry, entry kubernetes.InventoryEntry) bool {
	return slices.ContainsFunc(built, func(b kubernetes.InventoryEntry) bool {
		if b.Group != entry.Group || b.Kind != entry.Kind || b.Name != entry.Name {
			return false
		}
		return b.Namespace == entry.Namespace || entry.Namespace == "" || (b.Namespace == "" && entry.Namespace == "default")
	})
}

// placeFromBuild finds the namespace of a placement in the build of its Kustomization, or in the live
// inventory when there is no build.
func placeFromBuild(p placement, owner *layer) ([]string, *failure) {
	entries := owner.built
	if entries == nil {
		entries = owner.inventoryEntries()
	}
	namespaces := namespacesOf(entries)
	object := p.kind.object("", p.name)
	switch len(namespaces) {
	case 1:
		return namespaces, nil
	case 0:
		return nil, invalid(
			"windsor cannot find the namespace of the %s %s for the Kustomization %s because the input does not set it.",
			p.kind.kind,
			p.name,
			p.owner,
		).on(object)
	}
	return nil, invalid(
		"The Kustomization %s has more than one namespace, and the input does not set the namespaces of the %s %s.",
		p.owner,
		p.kind.kind,
		p.name,
	).on(object)
}

// inventoryEntries returns the objects that Flux recorded for the layer.
func (l *layer) inventoryEntries() []kubernetes.InventoryEntry {
	if l.live == nil {
		return nil
	}
	var entries []kubernetes.InventoryEntry
	ids, _ := inventory(l.live)
	for _, id := range ids {
		if entry, ok := kubernetes.DecodeInventoryID(id); ok {
			entries = append(entries, entry)
		}
	}
	return entries
}

// namespacesOf returns the namespaces that a Kustomization creates. When it creates none, it returns
// the namespaces that its objects are in.
func namespacesOf(entries []kubernetes.InventoryEntry) []string {
	var created, used []string
	for _, entry := range entries {
		if entry.Group == "" && entry.Kind == "Namespace" {
			created = append(created, entry.Name)
		} else if entry.Namespace != "" {
			used = append(used, entry.Namespace)
		}
	}
	if len(created) > 0 {
		used = created
	}
	slices.Sort(used)
	return slices.Compact(used)
}

// secretValue returns one decoded value of a Secret.
func secretValue(secret *unstructured.Unstructured, key string) []byte {
	encoded, _, _ := unstructured.NestedString(secret.Object, "data", key)
	value, _ := base64.StdEncoding.DecodeString(encoded)
	return value
}

// sourceKind returns the kind of the Flux object of a source.
func sourceKind(source blueprintv1alpha1.Source) resourceKind {
	if isOCI(source) {
		return ociKind
	}
	return gitKind
}

// isOCI reports whether a source is an artifact in a registry.
func isOCI(source blueprintv1alpha1.Source) bool {
	return len(source.Url) > len(ociScheme) && source.Url[:len(ociScheme)] == ociScheme
}
