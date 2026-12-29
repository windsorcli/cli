// The wait for Flux after the writes
// It reads the Ready condition of each Kustomization until all are ready or the time limit ends.

package directory

import (
	"context"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Constants
// =============================================================================

// Values of the Ready condition.
const (
	readyTrue    = "True"
	readyFalse   = "False"
	readyUnknown = "Unknown"
)

// outageLimit is the longest time without an answer from the API server during the wait.
const outageLimit = 2 * time.Minute

// =============================================================================
// Private Methods
// =============================================================================

// wait asks Flux to reconcile, and polls until each Kustomization of the input is ready and windsor placed
// each pending object. It tries again when the API server does not answer for a short time.
// A Kustomization that is not ready can recover, so only the time limit ends the wait.
func (e *engine) wait(ctx context.Context, s *survey, pending []*target) *failure {
	limit := waitLimit(e.request.kustomizations)
	end := e.now().Add(limit)
	answered := e.now()
	shown := map[string]string{}
	requested := false
	for {
		var failed *failure
		if pending, failed = e.place(ctx, pending); failed == nil && !requested {
			failed = e.requestReconcile(ctx, s)
			requested = failed == nil
		}
		if failed == nil {
			failed = e.observe(ctx, s)
		}
		e.showHealth(s, shown)
		now := e.now()
		if failed == nil {
			answered = now
			if len(pending) == 0 && s.notReady() == nil {
				return nil
			}
		} else if failed.class != outcomev1.ClassClusterUnavailable || now.Sub(answered) > outageLimit {
			return failed
		}
		if !now.Before(end) {
			if failed != nil {
				return failed
			}
			if l := s.notReady(); l != nil {
				return fail(
					outcomev1.ClassNotReady,
					"Kustomization %s is not ready after %s",
					l.entry.Name,
					limit,
				).on(kustomizationKind.object(l.entry.Namespace, l.entry.Name))
			}
			t := pending[0]
			return fail(
				outcomev1.ClassNotReady,
				"The namespace %s of the %s %s does not exist after %s",
				t.namespace,
				t.kind.kind,
				t.name,
				limit,
			).on(t.kind.object(t.namespace, t.name))
		}
		if err := pause(ctx, e.poll); err != nil {
			return asFailure(err)
		}
	}
}

// observe reads the health of each Kustomization of the input.
func (e *engine) observe(ctx context.Context, s *survey) *failure {
	revisions := map[string]string{}
	for _, l := range s.layers {
		revision, known := revisions[l.wanted.Source]
		if !known {
			var failed *failure
			if revision, failed = e.sourceRevision(ctx, l); failed != nil {
				return failed
			}
			revisions[l.wanted.Source] = revision
		}
		live, err := e.cluster.get(ctx, kustomizationKind, l.flux.Namespace, l.flux.Name)
		if err != nil {
			return readFailure(err, kustomizationKind.object(l.flux.Namespace, l.flux.Name))
		}
		if live != nil {
			l.live = live
		}
		l.entry.Health = layerHealth(live, l.requested, revision)
	}
	return nil
}

// sourceRevision returns the revision that a Kustomization must have. It is empty when Flux has not read
// a Git source since the request.
func (e *engine) sourceRevision(ctx context.Context, l *layer) (string, *failure) {
	namespace := e.request.input.Context.GitopsNamespace
	for _, source := range e.request.sources {
		if source.Name != l.wanted.Source {
			continue
		}
		if isOCI(source) {
			return source.Digest, nil
		}
		live, err := e.cluster.get(ctx, gitKind, namespace, source.Name)
		if err != nil {
			return "", readFailure(err, gitKind.object(namespace, source.Name))
		}
		if live == nil || !isObserved(live, l.requested) {
			return "", nil
		}
		revision, _, _ := unstructured.NestedString(live.Object, "status", "artifact", "revision")
		return revision, nil
	}
	return "", nil
}

// showHealth writes one line for each Kustomization whose health changed.
func (e *engine) showHealth(s *survey, shown map[string]string) {
	for _, l := range s.layers {
		health := l.entry.Health
		text := health.Ready + " " + health.Reason
		if shown[l.entry.Name] == text {
			continue
		}
		shown[l.entry.Name] = text
		if health.Ready == readyTrue {
			e.progress("The Kustomization %s is ready.", l.entry.Name)
		} else {
			e.progress(
				"The Kustomization %s is not ready: %s",
				l.entry.Name,
				strings.TrimSpace(health.Reason+" "+strings.Join(strings.Fields(health.Message), " ")),
			)
		}
	}
}

// notReady returns the first Kustomization of the input that is not ready.
func (s *survey) notReady() *layer {
	for _, l := range s.layers {
		if l.entry.Health.Ready != readyTrue {
			return l
		}
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// layerHealth returns the Ready condition of a Kustomization. A condition from before the last write, or
// for another revision of the source, does not count.
func layerHealth(live *unstructured.Unstructured, requested, revision string) *outcomev1.Health {
	none := &outcomev1.Health{Ready: readyUnknown, Reason: outcomev1.ReasonNotObserved}
	if live == nil || !isObserved(live, requested) {
		return none
	}
	health := readyCondition(live)
	if health.Ready == readyTrue {
		applied, _, _ := unstructured.NestedString(live.Object, "status", "lastAppliedRevision")
		if revision == "" || !strings.Contains(applied, revision) {
			return none
		}
	}
	return health
}

// isObserved reports whether Flux handled the current generation of an object and the last request. Another
// client can replace the request of this run with a later one.
func isObserved(live *unstructured.Unstructured, requested string) bool {
	observed, _, _ := unstructured.NestedInt64(live.Object, "status", "observedGeneration")
	handled, _, _ := unstructured.NestedString(live.Object, "status", "lastHandledReconcileAt")
	return observed == live.GetGeneration() && (requested == "" || handled == live.GetAnnotations()[requestedAnnotation])
}

// readyCondition returns the Ready condition of a Flux object.
func readyCondition(live *unstructured.Unstructured) *outcomev1.Health {
	conditions, _, _ := unstructured.NestedSlice(live.Object, "status", "conditions")
	for _, item := range conditions {
		condition, _ := item.(map[string]any)
		if condition["type"] != "Ready" {
			continue
		}
		ready, _ := condition["status"].(string)
		reason, _ := condition["reason"].(string)
		message, _ := condition["message"].(string)
		if ready != readyTrue && ready != readyFalse {
			ready = readyUnknown
		}
		return &outcomev1.Health{Ready: ready, Reason: firstText(reason, "NoReason"), Message: message}
	}
	return &outcomev1.Health{Ready: readyUnknown, Reason: outcomev1.ReasonNotObserved}
}

// waitLimit returns the sum of the timeouts of the longest chain of dependencies.
func waitLimit(kustomizations []blueprintv1alpha1.Kustomization) time.Duration {
	byName := map[string]*blueprintv1alpha1.Kustomization{}
	for i := range kustomizations {
		byName[kustomizations[i].Name] = &kustomizations[i]
	}
	limits := map[string]time.Duration{}
	var chain func(name string) time.Duration
	chain = func(name string) time.Duration {
		k := byName[name]
		if k == nil {
			return 0
		}
		if limit, found := limits[name]; found {
			return limit
		}
		limits[name] = 0
		own, longest := constants.DefaultFluxKustomizationTimeout, time.Duration(0)
		if k.Timeout != nil && k.Timeout.Duration > 0 {
			own = k.Timeout.Duration
		}
		for _, dependency := range k.DependsOn {
			longest = max(longest, chain(dependency))
		}
		limits[name] = own + longest
		return limits[name]
	}
	longest := time.Duration(0)
	for name := range byName {
		longest = max(longest, chain(name))
	}
	if longest == 0 {
		return constants.DefaultKustomizationWaitTotalTimeout
	}
	return longest
}
