// The kubernetes_manager_approval file holds the methods of the BaseKubernetesManager for a held
// run. A run is an object of the blueprint controller in the gitops namespace. The methods read the
// run and create the Approval that releases it.

package kubernetes

import (
	"errors"

	"github.com/windsorcli/cli/internal/werror"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// =============================================================================
// Constants
// =============================================================================

const (
	controllerAPIVersion = "windsorcli.dev/v1alpha1"

	// RunPhaseHeld is the phase of a run that waits for an Approval.
	RunPhaseHeld = "Held"

	// HoldReasonDeleteNotShown is the reason of a hold on a delete that windsor showed to nobody.
	HoldReasonDeleteNotShown = "DeleteNotShown"
)

var (
	runsGVR               = schema.GroupVersionResource{Group: "windsorcli.dev", Version: "v1alpha1", Resource: "runs"}
	approvalsGVR          = schema.GroupVersionResource{Group: "windsorcli.dev", Version: "v1alpha1", Resource: "approvals"}
	selfSubjectReviewsGVR = schema.GroupVersionResource{Group: "authentication.k8s.io", Version: "v1", Resource: "selfsubjectreviews"}
)

// ErrRunNotFound is the error of GetRun when the cluster has no run with the name.
var ErrRunNotFound = errors.New("run not found")

// ErrNoRunResource is the error of GetRun when the cluster has no Run resource type.
var ErrNoRunResource = errors.New("the cluster has no Run resource")

// =============================================================================
// Types
// =============================================================================

// Run is the part of a Run object that an approval needs.
type Run struct {
	Name       string
	Namespace  string
	Phase      string
	PlanDigest string
	Holds      []RunHold
}

// RunHold is one reason why a run is held. Kind is empty when the hold is not on one object.
type RunHold struct {
	Reason    string
	Message   string
	Group     string
	Kind      string
	Namespace string
	Name      string
	// Cascades means that the delete also removes every object in it.
	Cascades bool
	// Recreate means that windsor deletes the object to create it again.
	Recreate bool
}

// runStatus is the status of a Run object, decoded from the cluster.
type runStatus struct {
	Phase      string `json:"phase"`
	PlanDigest string `json:"planDigest"`
	Holds      []struct {
		Reason   string `json:"reason"`
		Message  string `json:"message"`
		Cascades bool   `json:"cascades"`
		Recreate bool   `json:"recreate"`
		Object   struct {
			Group     string `json:"group"`
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"object"`
	} `json:"holds"`
}

// =============================================================================
// Public Methods
// =============================================================================

// GetRun returns the run with the name from the gitops namespace. It returns ErrRunNotFound when
// there is no such run, and ErrNoRunResource when the controller is not installed.
func (k *BaseKubernetesManager) GetRun(name string) (Run, error) {
	namespace := k.gitopsNamespace()
	obj, err := k.client.GetResource(runsGVR, namespace, name)
	if err != nil {
		if apierrors.IsNotFound(err) && apierrors.HasStatusCause(err, metav1.CauseTypeUnexpectedServerResponse) {
			return Run{}, ErrNoRunResource
		}
		if apierrors.IsNotFound(err) {
			return Run{}, ErrRunNotFound
		}
		return Run{}, werror.Errorf("failed to get run %s/%s: %w", namespace, name, err)
	}

	var status runStatus
	if raw, ok := obj.Object["status"].(map[string]any); ok {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &status); err != nil {
			return Run{}, werror.Errorf("failed to read the status of run %s/%s: %w", namespace, name, err)
		}
	}
	run := Run{Name: name, Namespace: namespace, Phase: status.Phase, PlanDigest: status.PlanDigest}
	for _, h := range status.Holds {
		run.Holds = append(run.Holds, RunHold{
			Reason:    h.Reason,
			Message:   h.Message,
			Group:     h.Object.Group,
			Kind:      h.Object.Kind,
			Namespace: h.Object.Namespace,
			Name:      h.Object.Name,
			Cascades:  h.Cascades,
			Recreate:  h.Recreate,
		})
	}
	return run, nil
}

// CreateApproval creates an Approval of the run in the gitops namespace and returns its name. The
// Approval records the plan digest and the user name that the cluster gives for the caller. The
// cluster refuses an Approval in the name of another user.
func (k *BaseKubernetesManager) CreateApproval(runName, planDigest string) (string, error) {
	user, err := k.currentUsername()
	if err != nil {
		return "", err
	}
	approval := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": controllerAPIVersion,
		"kind":       "Approval",
		"metadata": map[string]any{
			"generateName": runName + "-",
			"namespace":    k.gitopsNamespace(),
		},
		"spec": map[string]any{
			"runRef":     map[string]any{"name": runName},
			"planDigest": planDigest,
			"approvedBy": user,
		},
	}}
	created, err := k.client.CreateResource(approvalsGVR, approval)
	if err != nil {
		return "", werror.Errorf("failed to create the Approval of run %s: %w", runName, err)
	}
	return created.GetName(), nil
}

// =============================================================================
// Private Methods
// =============================================================================

// currentUsername returns the user name that the API server gives for the current credentials.
func (k *BaseKubernetesManager) currentUsername() (string, error) {
	review := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "authentication.k8s.io/v1",
		"kind":       "SelfSubjectReview",
	}}
	result, err := k.client.CreateResource(selfSubjectReviewsGVR, review)
	if err != nil {
		return "", werror.Errorf("failed to read your user name from the cluster: %w", err)
	}
	user, _, err := unstructured.NestedString(result.Object, "status", "userInfo", "username")
	if err != nil || user == "" {
		return "", werror.Errorf("the cluster gave no user name for your credentials")
	}
	return user, nil
}
