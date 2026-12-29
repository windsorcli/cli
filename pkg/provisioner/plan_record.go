// The plan record methods of the Provisioner connect a plan to the apply run that follows it.
// It provides RecordPlan, HasPlanRecord, CheckPlanRecord, ClearPlanRecord, and the PlanCheck type.
// A plan saves a record of its changes in the scratch directory of the context.
// An apply run plans again and compares that plan with the record. Each run deletes a record that it makes stale.

package provisioner

import (
	"context"
	"fmt"
	"strings"
	"time"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	fluxinfra "github.com/windsorcli/cli/pkg/provisioner/flux"
	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
)

// =============================================================================
// Constants
// =============================================================================

// maxRecordAge is the age at which a record no longer counts for a run on a terminal.
const maxRecordAge = time.Hour

// =============================================================================
// Types
// =============================================================================

// PlanCheck is the comparison of a saved plan record with the plan of an apply run.
// Summary is the plan of the apply run, and Age is the time since the saved plan.
// Unknown names the components that Terraform could not plan, so Windsor did not compare their changes.
type PlanCheck struct {
	Summary     *PlanSummary
	Age         time.Duration
	Differences []string
	Unknown     []string
}

// =============================================================================
// Public Methods
// =============================================================================

// RecordPlan runs a plan and saves the record of its changes. It deletes the earlier record first.
// It returns the error of the plan, and saves no record then.
// When only the record fails, it shows a warning that gives the reason and returns nil.
func (i *Provisioner) RecordPlan(
	ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, scope planrecord.Scope, plan func() error,
) error {
	if err := i.ClearPlanRecord(); err != nil {
		return err
	}
	recorder, err := planrecord.NewRecorder(i.shell)
	if err != nil {
		return err
	}
	if err := i.planWithRecorder(recorder, scope, plan); err != nil {
		return err
	}
	if err := i.savePlanRecord(recorder, blueprint, scope); err != nil {
		presenter.Warn(ctx, i.shell.ScrubSecrets(fmt.Sprintf("Windsor did not save a record of this plan: %v", err)))
	}
	return nil
}

// HasPlanRecord reports whether a saved record counts for a run with this scope.
// It returns false when Windsor cannot read the record. CheckPlanRecord gives that error.
func (i *Provisioner) HasPlanRecord(scope planrecord.Scope, onTerminal bool) bool {
	saved, err := i.planStore().Load()
	if err != nil || saved == nil {
		return false
	}
	return i.ignoredRecordReason(saved, scope, i.Shims.Now().Sub(saved.Time), onTerminal) == ""
}

// CheckPlanRecord plans the scope of an apply run and compares that plan with the saved record.
// It returns nil, and does not plan, when no saved record counts for the run.
// On a terminal, a record that is older than one hour does not count.
// It drops the cached Terraform outputs, so the run that follows reads each output again.
func (i *Provisioner) CheckPlanRecord(
	ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, scope planrecord.Scope, onTerminal bool,
) (*PlanCheck, error) {
	saved, err := i.planStore().Load()
	if err != nil || saved == nil {
		return nil, err
	}
	age := i.Shims.Now().Sub(saved.Time)
	if reason := i.ignoredRecordReason(saved, scope, age, onTerminal); reason != "" {
		presenter.Message(ctx, "Windsor does not use the saved plan, because "+reason+".")
		return nil, nil
	}
	recorder, err := planrecord.NewRecorderFor(saved, i.shell)
	if err != nil {
		return nil, err
	}
	if provider := i.runtime.TerraformProvider; provider != nil {
		defer provider.ClearOutputs()
	}
	check := &PlanCheck{Age: age}
	if err := presenter.Track(ctx, "plan", "Comparing with the saved plan", func(context.Context) error {
		return i.planWithRecorder(recorder, scope, func() (err error) {
			check.Summary, err = i.summarizeScope(blueprint, scope)
			return err
		})
	}); err != nil {
		return nil, werror.Wrap(err, "failed to plan the changes to compare with the saved plan")
	}
	current, err := i.buildPlanRecord(recorder, blueprint, scope)
	if err != nil {
		return nil, werror.New("Windsor cannot compare the current state with the saved plan.",
			"Correct the error, and run windsor plan again.", err)
	}
	check.Differences = planrecord.Compare(saved, current)
	for _, component := range current.Terraform {
		if component.Result == planrecord.ResultUnknown {
			check.Unknown = append(check.Unknown, component.ID)
		}
	}
	return check, nil
}

// ClearPlanRecord deletes the saved plan record. A record that does not exist is not an error.
func (i *Provisioner) ClearPlanRecord() error {
	return i.planStore().Delete()
}

// Err returns an error that names each difference, or nil when the saved plan matches.
func (c *PlanCheck) Err() error {
	if len(c.Differences) == 0 {
		return nil
	}
	return werror.New("The current plan is different from the saved plan. Windsor applied nothing.\n  "+
		strings.Join(c.Differences, "\n  "),
		"Run windsor plan again, examine the changes, and then apply them.", nil)
}

// =============================================================================
// Private Methods
// =============================================================================

// clearChangedRecord deletes the saved plan record before a run changes the items of the scope.
// It keeps the record of this context only when the record and the scope have no item in common.
// It also deletes a record that it cannot read, because no run can use that record.
func (i *Provisioner) clearChangedRecord(scope planrecord.Scope) error {
	record, err := i.planStore().Load()
	if err == nil && record != nil && record.FormatVersion == planrecord.FormatVersion &&
		record.Context == i.contextName && !record.Scope.Overlaps(scope) {
		return nil
	}
	return i.ClearPlanRecord()
}

// planStore returns the store of the plan record of the current context.
func (i *Provisioner) planStore() *planrecord.Store {
	return planrecord.NewStore(i.runtime.WindsorScratchPath, &i.Shims.Shims)
}

// planWithRecorder runs a plan while the Terraform stack gives each component plan to the recorder.
func (i *Provisioner) planWithRecorder(recorder *planrecord.Recorder, scope planrecord.Scope, plan func() error) error {
	if scope.Kind != planrecord.ScopeKustomize {
		if err := i.ensureTerraformStack(); err != nil {
			return err
		}
	}
	if i.TerraformStack != nil {
		i.TerraformStack.SetPlanRecorder(recorder)
		defer i.TerraformStack.SetPlanRecorder(nil)
	}
	return plan()
}

// savePlanRecord writes the record of a finished plan to the scratch directory.
func (i *Provisioner) savePlanRecord(
	recorder *planrecord.Recorder, blueprint *blueprintv1alpha1.Blueprint, scope planrecord.Scope,
) error {
	record, err := i.buildPlanRecord(recorder, blueprint, scope)
	if err != nil {
		return err
	}
	return i.planStore().Save(record)
}

// buildPlanRecord returns the record of a finished plan, with the CRD kustomizations that Windsor generates.
// The record has no Terraform components when Terraform is off for the context.
// It registers the secrets of the terraform directory first, so each scope hides the same values.
func (i *Provisioner) buildPlanRecord(
	recorder *planrecord.Recorder, blueprint *blueprintv1alpha1.Blueprint, scope planrecord.Scope,
) (*planrecord.Record, error) {
	if blueprint == nil {
		return nil, werror.Errorf("blueprint not provided")
	}
	if provider := i.runtime.TerraformProvider; provider != nil {
		if err := provider.RegisterScopedSecrets(); err != nil {
			return nil, err
		}
	}
	if i.TerraformStack == nil && len(blueprint.TerraformComponents) > 0 {
		withoutTerraform := *blueprint
		withoutTerraform.TerraformComponents = nil
		blueprint = &withoutTerraform
	}
	return recorder.Build(planrecord.Header{
		Context:    i.contextName,
		Scope:      scope,
		Time:       i.Shims.Now().UTC(),
		CLIVersion: constants.Version,
	}, withCrdLayer(blueprint))
}

// summarizeScope returns the summary plan of the part of the blueprint that the scope includes.
func (i *Provisioner) summarizeScope(
	blueprint *blueprintv1alpha1.Blueprint, scope planrecord.Scope,
) (*PlanSummary, error) {
	switch {
	case scope.Kind == planrecord.ScopeTerraform && scope.Name == "":
		return i.PlanTerraformSummary(blueprint)
	case scope.Kind == planrecord.ScopeTerraform:
		plan, err := i.PlanTerraformComponentSummary(blueprint, scope.Name)
		return &PlanSummary{Terraform: []terraforminfra.TerraformComponentPlan{plan}}, err
	case scope.Kind == planrecord.ScopeKustomize && scope.Name == "":
		return i.PlanKustomizeSummary(blueprint)
	case scope.Kind == planrecord.ScopeKustomize:
		plan, err := i.PlanKustomizeComponentSummary(blueprint, scope.Name)
		return &PlanSummary{Kustomize: []fluxinfra.KustomizePlan{plan}}, err
	}
	return i.PlanAll(blueprint)
}

// ignoredRecordReason returns why a saved record does not count for a run, or "" when it counts.
func (i *Provisioner) ignoredRecordReason(
	saved *planrecord.Record, scope planrecord.Scope, age time.Duration, onTerminal bool,
) string {
	switch {
	case !saved.Matches(i.contextName, scope):
		return "it does not cover this run"
	case onTerminal && (age > maxRecordAge || age < 0):
		return "it is not from the last hour"
	}
	return ""
}
