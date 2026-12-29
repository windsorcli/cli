package provisioner_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
)

// =============================================================================
// Test Setup
// =============================================================================

// planRecordHarness is a provisioner with a Terraform stack that plans one value for each component.
type planRecordHarness struct {
	prov      *provisioner.Provisioner
	mocks     *ProvisionerTestMocks
	recorder  *planrecord.Recorder
	blueprint *blueprintv1alpha1.Blueprint
	value     string
	planErr   error
	summaries int
	now       time.Time
}

// setupPlanRecord returns a harness for a blueprint with the components "network" and "cluster".
func setupPlanRecord(t *testing.T) *planRecordHarness {
	t.Helper()
	h := &planRecordHarness{
		mocks: setupProvisionerMocks(t),
		value: "v1",
		now:   time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		blueprint: &blueprintv1alpha1.Blueprint{
			Metadata:            blueprintv1alpha1.Metadata{Name: "test"},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "network"}, {Path: "cluster"}},
		},
	}
	h.mocks.Runtime.WindsorScratchPath = t.TempDir()
	stack := terraforminfra.NewMockStack()
	stack.SetPlanRecorderFunc = func(recorder *planrecord.Recorder) { h.recorder = recorder }
	stack.PlanSummaryFunc = func(*blueprintv1alpha1.Blueprint) []terraforminfra.TerraformComponentPlan {
		h.summaries++
		h.plan("network")
		h.plan("cluster")
		return []terraforminfra.TerraformComponentPlan{{ComponentID: "network"}, {ComponentID: "cluster"}}
	}
	stack.PlanComponentSummaryFunc = func(
		_ *blueprintv1alpha1.Blueprint, componentID string,
	) terraforminfra.TerraformComponentPlan {
		h.summaries++
		h.plan(componentID)
		return terraforminfra.TerraformComponentPlan{ComponentID: componentID}
	}
	h.prov = provisioner.NewProvisioner(h.mocks.Runtime, h.mocks.BlueprintHandler,
		&provisioner.Provisioner{TerraformStack: stack})
	h.prov.Shims.Now = func() time.Time { return h.now }
	return h
}

// plan gives the recorder the plan of one component, or its failure.
func (h *planRecordHarness) plan(componentID string) {
	h.recorder.AddReferences(componentID, nil, nil)
	if h.planErr != nil {
		h.recorder.AddFailure(componentID, h.planErr)
		return
	}
	_ = h.recorder.AddPlan(componentID, fmt.Appendf(nil,
		`{"format_version":"1.2","resource_changes":[{"address":"t.a","change":{"actions":["create"],"after":{"v":%q}}}]}`,
		h.value))
}

// save runs RecordPlan for the scope and fails the test on an error.
func (h *planRecordHarness) save(t *testing.T, scope planrecord.Scope) {
	t.Helper()
	err := h.prov.RecordPlan(context.Background(), h.blueprint, scope, func() error {
		if scope.Name != "" {
			h.plan(scope.Name)
			return nil
		}
		h.plan("network")
		h.plan("cluster")
		return nil
	})
	if err != nil {
		t.Fatalf("expected no error from RecordPlan, got %v", err)
	}
}

// path returns the path of the plan record.
func (h *planRecordHarness) path() string {
	return filepath.Join(h.mocks.Runtime.WindsorScratchPath, planrecord.Filename)
}

// exists returns true when the plan record is on disk.
func (h *planRecordHarness) exists() bool {
	_, err := os.Stat(h.path())
	return err == nil
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProvisioner_RecordPlan(t *testing.T) {
	terraform := planrecord.Scope{Kind: planrecord.ScopeTerraform}

	t.Run("SavesARecordThatOnlyTheUserCanRead", func(t *testing.T) {
		// Given a stack that plans two components
		h := setupPlanRecord(t)

		// When the plan is recorded
		h.save(t, terraform)

		// Then the file has mode 0600 and holds the context, the time, and both components
		info, err := os.Stat(h.path())
		if err != nil {
			t.Fatalf("expected a record, got %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("expected mode 0600, got %o", info.Mode().Perm())
		}
		data, _ := os.ReadFile(h.path())
		var record planrecord.Record
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatalf("expected a JSON record, got %v", err)
		}
		if record.Context != "test-context" || !record.Time.Equal(h.now) || len(record.Terraform) != 2 {
			t.Errorf("unexpected record: %+v", record)
		}
	})

	t.Run("DeletesTheEarlierRecordWhenThePlanFails", func(t *testing.T) {
		// Given a record of an earlier plan
		h := setupPlanRecord(t)
		h.save(t, terraform)
		planErr := errors.New("plan failed")

		// When the next plan fails
		err := h.prov.RecordPlan(context.Background(), h.blueprint, terraform, func() error { return planErr })

		// Then the error of the plan is returned and no record is left
		if !errors.Is(err, planErr) {
			t.Errorf("expected the plan error, got %v", err)
		}
		if h.exists() {
			t.Error("expected no record after a failed plan")
		}
	})

	t.Run("WarnsWhenOnlyTheRecordFails", func(t *testing.T) {
		// Given a component that the stack cannot plan
		h := setupPlanRecord(t)
		h.planErr = errors.New("no credentials")

		// When the plan itself succeeds
		var err error
		_, warn := captureMessages(t, func(ctx context.Context) {
			err = h.prov.RecordPlan(ctx, h.blueprint, terraform, func() error {
				h.plan("network")
				h.plan("cluster")
				return nil
			})
		})

		// Then a warning gives the reason and no record is saved
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if !strings.Contains(warn, "Windsor did not save a record of this plan") {
			t.Errorf("expected a warning about the record, got %q", warn)
		}
		if h.exists() {
			t.Error("expected no record")
		}
	})

	t.Run("StopsGivingPlansToTheRecorder", func(t *testing.T) {
		// Given a stack with a recorder during a plan
		h := setupPlanRecord(t)

		// When the plan is finished
		h.save(t, terraform)

		// Then the stack has no recorder
		if h.recorder != nil {
			t.Error("expected the recorder to be removed from the stack")
		}
	})
}

func TestProvisioner_CheckPlanRecord(t *testing.T) {
	terraform := planrecord.Scope{Kind: planrecord.ScopeTerraform}
	network := planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: "network"}

	t.Run("HasNoDifferencesWhenThePlanIsTheSame", func(t *testing.T) {
		// Given a record that is five minutes old
		h := setupPlanRecord(t)
		h.save(t, terraform)
		h.now = h.now.Add(5 * time.Minute)

		// When an apply run compares its plan
		check, err := h.prov.CheckPlanRecord(context.Background(), h.blueprint, terraform, true)

		// Then the check has the age, the summary, and no difference
		if err != nil || check == nil {
			t.Fatalf("expected a check, got %v and %v", check, err)
		}
		if check.Err() != nil || check.Age != 5*time.Minute || len(check.Summary.Terraform) != 2 {
			t.Errorf("unexpected check: %+v", check)
		}
	})

	t.Run("NamesTheComponentWithADifferentChange", func(t *testing.T) {
		// Given a record of one planned value
		h := setupPlanRecord(t)
		h.save(t, terraform)
		h.value = "v2"

		// When the apply run plans another value
		check, err := h.prov.CheckPlanRecord(context.Background(), h.blueprint, terraform, false)

		// Then the error names the component and says to plan again
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if check.Err() == nil {
			t.Fatal("expected a difference")
		}
		if text := check.Err().Error(); !strings.Contains(text, "network") ||
			!strings.Contains(text, "Windsor applied nothing") {
			t.Errorf("unexpected error text: %s", text)
		}
	})

	t.Run("ComparesOneComponentWithARecordOfAllComponents", func(t *testing.T) {
		// Given a record of both components
		h := setupPlanRecord(t)
		h.save(t, terraform)

		// When an apply run covers one component
		check, err := h.prov.CheckPlanRecord(context.Background(), h.blueprint, network, false)

		// Then the record counts and matches
		if err != nil || check == nil {
			t.Fatalf("expected a check, got %v and %v", check, err)
		}
		if check.Err() != nil {
			t.Errorf("expected no differences, got %v", check.Differences)
		}
	})

	t.Run("ReturnsAnErrorWhenAComponentCannotBePlanned", func(t *testing.T) {
		// Given a record and a component that the stack can no longer plan
		h := setupPlanRecord(t)
		h.save(t, terraform)
		h.planErr = errors.New("no credentials")

		// When the apply run plans
		check, err := h.prov.CheckPlanRecord(context.Background(), h.blueprint, terraform, false)

		// Then the check fails
		if err == nil || check != nil {
			t.Errorf("expected an error and no check, got %v and %v", check, err)
		}
	})

	t.Run("ReturnsAnErrorWhenTheRecordIsDamaged", func(t *testing.T) {
		// Given a record that is not JSON
		h := setupPlanRecord(t)
		if err := os.WriteFile(h.path(), []byte("not json"), 0o600); err != nil {
			t.Fatal(err)
		}

		// When the apply run reads it
		_, err := h.prov.CheckPlanRecord(context.Background(), h.blueprint, terraform, false)

		// Then the check fails
		if err == nil {
			t.Error("expected an error")
		}
	})

	ignored := []struct {
		name       string
		saved      *planrecord.Scope
		run        planrecord.Scope
		age        time.Duration
		context    string
		onTerminal bool
		message    string
	}{
		{name: "WhenNoRecordExists", run: terraform},
		{name: "OfOneComponentForAllComponents", saved: &network, run: terraform, message: "does not cover this run"},
		{name: "OfAnotherContext", saved: &terraform, run: terraform, context: "other", message: "does not cover this run"},
		{name: "OlderThanOneHourOnATerminal", saved: &terraform, run: terraform, age: time.Hour + time.Second,
			onTerminal: true, message: "not from the last hour"},
		{name: "FromTheFutureOnATerminal", saved: &terraform, run: terraform, age: -time.Minute,
			onTerminal: true, message: "not from the last hour"},
	}
	for _, tt := range ignored {
		t.Run("IgnoresARecord"+tt.name, func(t *testing.T) {
			// Given a saved record that does not count for the run
			h := setupPlanRecord(t)
			if tt.saved != nil {
				h.save(t, *tt.saved)
			}
			if tt.context != "" {
				h.rewriteContext(t, tt.context)
			}
			h.now = h.now.Add(tt.age)

			// When the apply run looks for a record
			var check *provisioner.PlanCheck
			var err error
			info, _ := captureMessages(t, func(ctx context.Context) {
				check, err = h.prov.CheckPlanRecord(ctx, h.blueprint, tt.run, tt.onTerminal)
			})

			// Then it does not plan, and a message gives the reason when a record exists
			if check != nil || err != nil || h.summaries != 0 {
				t.Errorf("expected no check, got %v, %v, and %d plans", check, err, h.summaries)
			}
			if !strings.Contains(info, tt.message) || (tt.message == "" && info != "") {
				t.Errorf("expected the message %q, got %q", tt.message, info)
			}
		})
	}

	t.Run("AcceptsAnOldRecordWithNoTerminal", func(t *testing.T) {
		// Given a record that is two days old
		h := setupPlanRecord(t)
		h.save(t, terraform)
		h.now = h.now.Add(48 * time.Hour)

		// When the apply run has no terminal
		check, err := h.prov.CheckPlanRecord(context.Background(), h.blueprint, terraform, false)

		// Then the record counts
		if err != nil || check == nil {
			t.Errorf("expected a check, got %v and %v", check, err)
		}
	})
}

func TestProvisioner_ClearPlanRecord(t *testing.T) {
	t.Run("DeletesTheRecordAndAcceptsAMissingOne", func(t *testing.T) {
		// Given a saved record
		h := setupPlanRecord(t)
		h.save(t, planrecord.Scope{Kind: planrecord.ScopeTerraform})

		// When it is cleared two times
		first, second := h.prov.ClearPlanRecord(), h.prov.ClearPlanRecord()

		// Then neither call fails and no record is left
		if first != nil || second != nil {
			t.Errorf("expected no errors, got %v and %v", first, second)
		}
		if h.exists() {
			t.Error("expected no record")
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

// rewriteContext changes the context name in the saved record.
func (h *planRecordHarness) rewriteContext(t *testing.T, name string) {
	t.Helper()
	data, err := os.ReadFile(h.path())
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "test-context", name, 1))
	if err := os.WriteFile(h.path(), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
