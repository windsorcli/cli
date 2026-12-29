// The record methods give each Terraform plan of a run to the plan recorder.
// They read the plan file with terraform show, after the plan and before the cleanup of a component.
// They do nothing when the run has no recorder.
// A problem in these methods goes to the recorder only, so it does not stop the plan.

package terraform

import (
	"fmt"
	"path/filepath"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
	envvars "github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Public Methods
// =============================================================================

// SetPlanRecorder sets the recorder that gets the plan of each component. A nil recorder stops the recording.
func (s *TerraformStack) SetPlanRecorder(recorder *planrecord.Recorder) {
	s.planRecorder = recorder
}

// =============================================================================
// Private Methods
// =============================================================================

// recordReferences records the outputs of other components that the inputs of a component read.
func (s *TerraformStack) recordReferences(component *blueprintv1alpha1.TerraformComponent) {
	if s.planRecorder == nil {
		return
	}
	references, err := s.runtime.TerraformProvider.GetOutputReferences(component.GetID())
	if err != nil {
		s.planRecorder.AddFailure(component.GetID(), err)
		return
	}
	s.planRecorder.AddReferences(component.GetID(), references.Components, references.Missing)
}

// recordPlan records the plan file that the last plan of the component wrote.
func (s *TerraformStack) recordPlan(component *blueprintv1alpha1.TerraformComponent, planEnv map[string]string, terraformArgs *envvars.TerraformArgs) {
	if s.planRecorder == nil || s.planRecorder.IsUnknown(component.GetID()) {
		return
	}
	document, err := s.showPlan(component, planEnv, terraformArgs)
	if err != nil {
		s.planRecorder.AddFailure(component.GetID(), err)
		return
	}
	s.recordPlanDocument(component, document)
}

// recordPlanDocument records the JSON form of the plan of a component.
func (s *TerraformStack) recordPlanDocument(component *blueprintv1alpha1.TerraformComponent, document string) {
	if s.planRecorder == nil || s.planRecorder.IsUnknown(component.GetID()) {
		return
	}
	if err := s.planRecorder.AddPlan(component.GetID(), []byte(document)); err != nil {
		s.planRecorder.AddFailure(component.GetID(), err)
	}
}

// recordNewComponent plans a component that has no state and records the plan. It prints nothing.
func (s *TerraformStack) recordNewComponent(component *blueprintv1alpha1.TerraformComponent, planEnv map[string]string, terraformArgs *envvars.TerraformArgs) {
	if s.planRecorder == nil || s.planRecorder.IsUnknown(component.GetID()) {
		return
	}
	planArgs := []string{fmt.Sprintf("-chdir=%s", component.FullPath), "plan", "-json", "-no-color"}
	planArgs = append(planArgs, terraformArgs.PlanArgs...)
	output, err := s.runtime.Shell.ExecCaptureWithEnv(s.runtime.ToolsManager.GetTerraformCommand(), planEnv, planArgs...)
	if err != nil {
		wrapped := werror.Wrap(err, "error running terraform plan for %s", component.Path)
		s.recordFailure(component, wrapPlanError(wrapped, extractPlanErrorDiagnostics(output)))
		return
	}
	s.recordPlan(component, planEnv, terraformArgs)
}

// recordFailure records that the plan of a component failed. It does nothing when err is nil.
func (s *TerraformStack) recordFailure(component *blueprintv1alpha1.TerraformComponent, err error) {
	if s.planRecorder != nil && err != nil {
		s.planRecorder.AddFailure(component.GetID(), err)
	}
}

// showPlan returns the JSON form of the plan file of a component. The document can hold sensitive values,
// so it uses ExecCaptureWithEnv, which does not print the output in verbose mode.
func (s *TerraformStack) showPlan(component *blueprintv1alpha1.TerraformComponent, planEnv map[string]string, terraformArgs *envvars.TerraformArgs) (string, error) {
	planPath := filepath.ToSlash(filepath.Join(terraformArgs.TFDataDir, "terraform.tfplan"))
	showArgs := []string{fmt.Sprintf("-chdir=%s", component.FullPath), "show", "-json", planPath}
	output, err := s.runtime.Shell.ExecCaptureWithEnv(s.runtime.ToolsManager.GetTerraformCommand(), planEnv, showArgs...)
	if err != nil {
		return "", werror.Wrap(err, "error reading terraform plan JSON for %s", component.Path)
	}
	return output, nil
}
