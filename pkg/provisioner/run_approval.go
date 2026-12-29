// The run_approval file holds the methods of the Provisioner for a held run of the blueprint
// controller. It cleans the text of a run before it prints, and it approves only the plan that the
// user saw.

package provisioner

import (
	"errors"
	"fmt"
	"slices"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
)

// =============================================================================
// Public Methods
// =============================================================================

// ReadRun returns the run with the name. A marker replaces each sensitive value in the hold text,
// and the text has no control characters. It returns an error when the run does not exist, or when
// the cluster does not answer.
func (i *Provisioner) ReadRun(name string) (kubernetes.Run, error) {
	if i.KubernetesManager == nil {
		return kubernetes.Run{}, werror.Errorf("kubernetes manager not configured")
	}
	hidden, err := i.sensitiveForms()
	if err != nil {
		return kubernetes.Run{}, err
	}
	run, err := i.KubernetesManager.GetRun(name)
	if err != nil {
		return kubernetes.Run{}, runReadError(name, err)
	}
	for n := range run.Holds {
		h := &run.Holds[n]
		for _, field := range []*string{&h.Reason, &h.Message, &h.Kind, &h.Namespace, &h.Name} {
			*field = i.cleanStatusText(*field, hidden)
		}
	}
	return run, nil
}

// ApproveRun creates an Approval for the plan of shown and returns the name of the Approval. It
// reads the run again first. It returns an error, and creates nothing, when the run is no longer
// held, when its plan has a different digest, or when its holds differ.
func (i *Provisioner) ApproveRun(shown kubernetes.Run) (string, error) {
	current, err := i.ReadRun(shown.Name)
	if err != nil {
		return "", err
	}
	again := fmt.Sprintf("Run 'windsor approve %s' again to see the new holds.", shown.Name)
	if current.Phase != kubernetes.RunPhaseHeld {
		return "", werror.New(fmt.Sprintf("run %q is no longer held", shown.Name), again, nil)
	}
	if current.PlanDigest != shown.PlanDigest {
		return "", werror.New(fmt.Sprintf("the plan of run %q changed after windsor showed it", shown.Name), again, nil)
	}
	if !slices.Equal(current.Holds, shown.Holds) {
		return "", werror.New(fmt.Sprintf("the holds of run %q changed after windsor showed them", shown.Name), again, nil)
	}
	name, err := i.KubernetesManager.CreateApproval(shown.Name, shown.PlanDigest)
	if err != nil {
		return "", werror.New(fmt.Sprintf("cannot approve run %q", shown.Name), "Check that your user can create approvals in the namespace of Flux.", err)
	}
	return name, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// runReadError gives the error of a failed run read the hint for its cause.
func runReadError(name string, err error) error {
	switch {
	case errors.Is(err, kubernetes.ErrRunNotFound):
		return werror.New(fmt.Sprintf("run %q not found", name), "Run 'kubectl get runs -A' to list the runs.", nil)
	case errors.Is(err, kubernetes.ErrNoRunResource):
		return werror.New("the cluster of this context has no Run resource", "Install the blueprint controller, or change the context.", nil)
	default:
		return werror.New("cannot read the cluster of this context", "Check that the cluster runs and that this computer can reach it.", err)
	}
}
