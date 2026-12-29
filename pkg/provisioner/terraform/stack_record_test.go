package terraform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
	terraformRuntime "github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Setup
// =============================================================================

// recordFixture is a stack with a plan recorder and a list of its plan and plan file commands.
type recordFixture struct {
	stack    *TerraformStack
	mocks    *TerraformTestMocks
	recorder *planrecord.Recorder
	captured []string
}

// setupRecordFixture returns a stack whose components have the given state and one planned resource.
func setupRecordFixture(t *testing.T, state string) *recordFixture {
	t.Helper()
	mocks := setupWindsorStackMocks(t)
	recorder, err := planrecord.NewRecorder(mocks.Shell)
	if err != nil {
		t.Fatal(err)
	}
	f := &recordFixture{mocks: mocks, recorder: recorder}
	f.stack = NewStack(mocks.Runtime).(*TerraformStack)
	f.stack.shims = mocks.Shims
	f.stack.SetPlanRecorder(recorder)
	mocks.Shell.ExecSilentWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
		if len(args) > 2 && args[1] == "show" && args[2] == "-json" {
			return state, nil
		}
		return `{"type":"change_summary","changes":{"add":1,"change":0,"remove":0}}`, nil
	}
	mocks.Shell.ExecCaptureWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
		if !strings.HasSuffix(args[len(args)-1], ".tfplan") && args[1] == "show" {
			return state, nil
		}
		f.captured = append(f.captured, args[1])
		if args[1] == "show" {
			return `{"format_version":"1.2","resource_changes":[` +
				`{"address":"t.a","change":{"actions":["create"],"after":{}}}]}`, nil
		}
		return "", nil
	}
	return f
}

// missOutputOf makes a component read an output that does not exist.
func (f *recordFixture) missOutputOf(componentID string) {
	f.mocks.Runtime.TerraformProvider = &missingOutputProvider{
		TerraformProvider: f.mocks.Runtime.TerraformProvider,
		componentID:       componentID,
	}
}

// build returns the Terraform components of the record of all plans that the recorder got.
func (f *recordFixture) build(t *testing.T) ([]planrecord.Component, error) {
	t.Helper()
	bp := createTestBlueprint()
	bp.Kustomizations = nil
	record, err := f.recorder.Build(planrecord.Header{Scope: planrecord.Scope{Kind: planrecord.ScopeTerraform}}, bp)
	if err != nil {
		return nil, err
	}
	return record.Terraform, nil
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestTerraformStack_SetPlanRecorder(t *testing.T) {
	const (
		emptyState = `{"values":{"root_module":{"resources":[]}}}`
		someState  = `{"values":{"root_module":{"resources":[{"address":"t.a"}]}}}`
	)

	t.Run("RecordsThePlanFileOfEachComponent", func(t *testing.T) {
		// Given a stack with a recorder and components that have state
		f := setupRecordFixture(t, someState)

		// When the stack plans
		f.stack.PlanSummary(createTestBlueprint())

		// Then the record has the planned resource of each component
		components, err := f.build(t)
		if err != nil {
			t.Fatalf("expected a record, got %v", err)
		}
		if len(components) != 2 || len(components[0].Changes) != 1 || components[0].Changes[0].Address != "t.a" {
			t.Errorf("unexpected components: %+v", components)
		}
	})

	t.Run("PlansANewComponentForTheRecord", func(t *testing.T) {
		// Given components with no state
		f := setupRecordFixture(t, emptyState)

		// When the stack plans
		results := f.stack.PlanSummary(createTestBlueprint())

		// Then each new component gets a plan that the summary does not show
		components, err := f.build(t)
		if err != nil || len(components) != 2 || len(components[1].Changes) != 1 {
			t.Fatalf("expected two components with changes, got %+v and %v", components, err)
		}
		if got := strings.Join(f.captured, " "); got != "plan show plan show" {
			t.Errorf("expected a plan and a show for each component, got %q", got)
		}
		if !results[0].IsNew {
			t.Error("expected the summary to show a new component")
		}
	})

	t.Run("MarksAComponentUnknownWhenAnOutputIsMissingAndItsPlanFails", func(t *testing.T) {
		// Given a first component that needs an output that does not exist, and that Terraform cannot plan
		f := setupRecordFixture(t, emptyState)
		f.missOutputOf("remote/path")
		capture := f.mocks.Shell.ExecCaptureWithEnvFunc
		f.mocks.Shell.ExecCaptureWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if args[1] == "plan" && strings.HasSuffix(args[0], filepath.FromSlash("remote/path")) {
				return "", errors.New("no value for a required variable")
			}
			return capture(command, env, args...)
		}

		// When the stack plans
		f.stack.PlanSummary(createTestBlueprint())

		// Then the record marks only the first component as unknown
		components, err := f.build(t)
		if err != nil {
			t.Fatalf("expected a record, got %v", err)
		}
		if components[0].Result != planrecord.ResultUnknown || components[1].Result == planrecord.ResultUnknown {
			t.Errorf("unexpected results: %+v", components)
		}
	})

	t.Run("KeepsTheChangesOfAComponentThatTerraformPlansWithoutAnOutput", func(t *testing.T) {
		// Given a component that needs an output that does not exist, and that Terraform can plan
		f := setupRecordFixture(t, someState)
		f.missOutputOf("remote/path")

		// When the stack plans
		f.stack.PlanSummary(createTestBlueprint())

		// Then the record has the changes of the component
		components, err := f.build(t)
		if err != nil {
			t.Fatalf("expected a record, got %v", err)
		}
		if components[0].Result == planrecord.ResultUnknown || len(components[0].Changes) != 1 {
			t.Errorf("expected the changes of the component, got %+v", components[0])
		}
	})

	t.Run("DeletesThePlanFileOfANewComponent", func(t *testing.T) {
		// Given components with no state
		f := setupRecordFixture(t, emptyState)
		var removed []string
		f.stack.shims.Remove = func(path string) error {
			removed = append(removed, filepath.Base(path))
			return nil
		}

		// When the stack plans
		f.stack.PlanSummary(createTestBlueprint())

		// Then the stack deletes one plan file for each component
		count := 0
		for _, name := range removed {
			if name == "terraform.tfplan" {
				count++
			}
		}
		if count != 2 {
			t.Errorf("expected two deleted plan files, got %v", removed)
		}
	})

	t.Run("ReadsAPlanThatHoldsANumericSecret", func(t *testing.T) {
		// Given a plan with a number that is also a registered secret
		f := setupRecordFixture(t, someState)
		f.mocks.Shell.ExecCaptureUnscrubbedWithEnvFunc = func(_ string, _ map[string]string, _ ...string) (string, error) {
			return `{"format_version":"1.2","resource_changes":[` +
				`{"address":"t.a","change":{"actions":["create"],"after":{"pin":12345678}}}]}`, nil
		}
		f.mocks.Shell.ScrubSecretsFunc = func(text string) string {
			return strings.ReplaceAll(text, "12345678", "********")
		}

		// When the stack plans
		f.stack.PlanSummary(createTestBlueprint())

		// Then the record names the attribute and leaves out its value
		components, err := f.build(t)
		if err != nil {
			t.Fatalf("expected a record, got %v", err)
		}
		if got := components[0].Changes[0].Sensitive; len(got) != 1 || got[0] != "pin" {
			t.Errorf("expected the sensitive attribute pin, got %v", got)
		}
	})

	t.Run("HidesASecretInTheErrorOfAPlan", func(t *testing.T) {
		// Given a plan that fails with one message that holds a secret and one that does not
		f := setupRecordFixture(t, someState)
		capture := f.mocks.Shell.ExecCaptureWithEnvFunc
		f.mocks.Shell.ExecCaptureWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if args[1] != "plan" {
				return capture(command, env, args...)
			}
			return `{"@level":"error","type":"diagnostic","diagnostic":{"severity":"error","summary":"bad pass\\u0026word"}}` + "\n" +
				`{"@level":"error","type":"diagnostic","diagnostic":{"severity":"error","summary":"bad region"}}`, errors.New("exit 1")
		}
		f.mocks.Shell.HoldsSecretFunc = func(text string) bool { return strings.Contains(text, "pass&word") }

		// When the stack plans
		results := f.stack.PlanSummary(createTestBlueprint())

		// Then the error shows only the message without the secret
		if results[0].Err == nil {
			t.Fatal("expected an error")
		}
		message := results[0].Err.Error()
		if strings.Contains(message, "pass&word") || !strings.Contains(message, "bad region") {
			t.Errorf("unexpected error text: %q", message)
		}
	})

	t.Run("HasNoRecordWhenTerraformCannotShowAPlan", func(t *testing.T) {
		// Given a terraform command that cannot read the plan file
		f := setupRecordFixture(t, someState)
		showErr := errors.New("show failed")
		f.mocks.Shell.ExecCaptureWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
			if strings.HasSuffix(args[len(args)-1], ".tfplan") {
				return "", showErr
			}
			return someState, nil
		}

		// When the stack plans
		f.stack.PlanSummary(createTestBlueprint())

		// Then the record cannot be built and the error keeps the cause
		if _, err := f.build(t); !errors.Is(err, showErr) {
			t.Errorf("expected the error of the show command, got %v", err)
		}
	})

	t.Run("RunsNoExtraCommandWithoutARecorder", func(t *testing.T) {
		// Given a stack with no recorder
		f := setupRecordFixture(t, emptyState)
		f.stack.SetPlanRecorder(nil)

		// When the stack plans
		f.stack.PlanSummary(createTestBlueprint())

		// Then no command captures a plan
		if len(f.captured) != 0 {
			t.Errorf("expected no captured commands, got %v", f.captured)
		}
	})

	t.Run("RecordsThePlansOfPlanAndPlanAll", func(t *testing.T) {
		// Given a stack with a recorder
		f := setupRecordFixture(t, someState)
		stdout := os.Stdout
		os.Stdout, _ = os.Open(os.DevNull)
		defer func() { os.Stdout = stdout }()

		// When the stack plans one component and then all components
		oneErr := f.stack.Plan(createTestBlueprint(), "remote/path")
		_, afterOne := f.build(t)
		allErr := f.stack.PlanAll(createTestBlueprint())
		_, afterAll := f.build(t)

		// Then the record is complete only after the plan of all components
		if oneErr != nil || allErr != nil {
			t.Fatalf("expected no errors, got %v and %v", oneErr, allErr)
		}
		if afterOne == nil || afterAll != nil {
			t.Errorf("expected an incomplete and then a complete record, got %v and %v", afterOne, afterAll)
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

// missingOutputProvider is a Terraform provider with one component that needs a missing output.
type missingOutputProvider struct {
	terraformRuntime.TerraformProvider
	componentID string
}

// GetOutputReferences returns a missing output for the one component, and no references for others.
func (p *missingOutputProvider) GetOutputReferences(componentID string) (terraformRuntime.OutputReferences, error) {
	if componentID == p.componentID {
		return terraformRuntime.OutputReferences{Components: []string{"net"}, Missing: []string{"net.id"}}, nil
	}
	return terraformRuntime.OutputReferences{}, nil
}
