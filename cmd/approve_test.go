// The approve_test package tests the approve command.
// It covers the display of the holds, the question, and each case that approves nothing.

package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	cliCmd "github.com/windsorcli/cli/cmd"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Setup
// =============================================================================

// approveFixture is a manager that serves one run and records the approved plan digests.
type approveFixture struct {
	setup    func(*ShowMocks)
	manager  *kubernetes.MockKubernetesManager
	run      kubernetes.Run
	approved []string
}

// newApproveFixture returns a manager that holds the run prod-7k2fd on one delete.
func newApproveFixture() *approveFixture {
	f := &approveFixture{manager: kubernetes.NewMockKubernetesManager(), run: kubernetes.Run{
		Name:       "prod-7k2fd",
		Phase:      kubernetes.RunPhaseHeld,
		PlanDigest: "sha256:" + strings.Repeat("a", 64),
		Holds: []kubernetes.RunHold{{
			Reason:    kubernetes.HoldReasonDeleteNotShown,
			Message:   "windsor did not show this delete to a user",
			Kind:      "PersistentVolumeClaim",
			Namespace: "system-db",
			Name:      "postgres-1",
		}},
	}}
	f.manager.GetRunFunc = func(string) (kubernetes.Run, error) { return f.run, nil }
	f.manager.CreateApprovalFunc = func(_, digest string) (string, error) {
		f.approved = append(f.approved, digest)
		return "prod-7k2fd-x7k2q", nil
	}
	return f
}

// runApprove runs approve with the answer on stdin. canAsk replaces the terminal check. It
// returns the text on stderr and the command error.
func runApprove(t *testing.T, f *approveFixture, answer string, canAsk bool) (string, error) {
	t.Helper()
	mocks := setupShowTest(t)
	if f.setup != nil {
		f.setup(mocks)
	}

	comp := composer.NewComposer(mocks.Runtime)
	comp.BlueprintHandler = mocks.BlueprintHandler
	proj := project.NewProject("", &project.Project{
		Runtime:     mocks.Runtime,
		Composer:    comp,
		Provisioner: provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: f.manager}),
	})

	original := *cliCmd.ApproveCanAsk
	*cliCmd.ApproveCanAsk = func() bool { return canAsk }
	t.Cleanup(func() { *cliCmd.ApproveCanAsk = original })

	stderr := new(bytes.Buffer)
	cmd := &cobra.Command{Use: "approve", RunE: cliCmd.ApproveCmd.RunE, SilenceUsage: true, SilenceErrors: true}
	cmd.SetIn(strings.NewReader(answer))
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"prod-7k2fd"})
	cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))

	err := cmd.Execute()
	return stderr.String(), err
}

// =============================================================================
// Test Cases
// =============================================================================

func TestApproveCmd(t *testing.T) {
	t.Run("ShowsTheDeleteAndApprovesOnYes", func(t *testing.T) {
		// Given a run held on one delete
		f := newApproveFixture()

		// When the user answers yes
		out, err := runApprove(t, f, "y\n", true)

		// Then windsor shows the delete and approves the digest of that plan
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		want := "Cluster layer        run prod-7k2fd is held\n\n" +
			"  This run deletes 1 object that was not in the plan:\n" +
			"    system-db  PersistentVolumeClaim/postgres-1\n\n" +
			"Delete it? [y/N] Approved run prod-7k2fd with Approval prod-7k2fd-x7k2q.\n"
		if out != want {
			t.Errorf("unexpected output:\n%q\nwant:\n%q", out, want)
		}
		if len(f.approved) != 1 || f.approved[0] != f.run.PlanDigest {
			t.Errorf("expected one approval of the shown digest, got %v", f.approved)
		}
	})

	t.Run("RedactsASensitiveValueThatCompositionAdds", func(t *testing.T) {
		// Given a hold message with a sensitive value that exists only after composition
		f := newApproveFixture()
		f.run.Holds = []kubernetes.RunHold{{Reason: "RepairLimit", Message: "cannot reach SUPERSECRET"}}
		f.setup = func(mocks *ShowMocks) {
			composed := false
			mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error { composed = true; return nil }
			mocks.BlueprintHandler.GetConfigScopeFunc = func() map[string]any {
				if !composed {
					return nil
				}
				return map[string]any{"registry": map[string]any{"password": "SUPERSECRET"}}
			}
			mocks.ConfigHandler.(*config.MockConfigHandler).GetSensitivePathsFunc = func() []string {
				return []string{"registry.password"}
			}
		}

		// When windsor shows the hold
		out, _ := runApprove(t, f, "n\n", true)

		// Then the value is not in the output
		if strings.Contains(out, "SUPERSECRET") || !strings.Contains(out, "cannot reach") {
			t.Errorf("expected the hold with the value redacted, got:\n%s", out)
		}
	})

	t.Run("MarksCascadingAndRecreatedDeletesAndListsOtherHolds", func(t *testing.T) {
		// Given a run with a cascading delete, a recreated object, and a repair limit
		f := newApproveFixture()
		f.run.Holds = []kubernetes.RunHold{
			{Reason: kubernetes.HoldReasonDeleteNotShown, Kind: "Namespace", Name: "system-db", Cascades: true},
			{Reason: kubernetes.HoldReasonDeleteNotShown, Kind: "ClusterRole", Name: "admin", Recreate: true},
			{Reason: "TooManyChanges", Message: "the repair changes 9 objects, and the limit is 5"},
		}

		// When the user answers yes
		out, err := runApprove(t, f, "yes\n", true)

		// Then each delete has its mark, and the question covers the whole run
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		for _, want := range []string{
			"This run deletes 2 objects that were not in the plan:",
			"system-db  Namespace/system-db   and every object in it",
			"-          ClusterRole/admin   (windsor deletes it to create it again)",
			"the repair changes 9 objects, and the limit is 5",
			"Approve this run? [y/N]",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("expected %q in:\n%s", want, out)
			}
		}
	})

	t.Run("RefusedQuestionApprovesNothing", func(t *testing.T) {
		for _, answer := range []string{"n\n", "\n", "", "sure\n"} {
			// Given a held run
			f := newApproveFixture()

			// When the user does not answer yes
			_, err := runApprove(t, f, answer, true)

			// Then the run stays held and the command fails
			if err == nil || !strings.Contains(err.Error(), "still held") {
				t.Errorf("answer %q: expected a still-held error, got %v", answer, err)
			}
			if len(f.approved) != 0 {
				t.Errorf("answer %q: expected no approval, got %v", answer, f.approved)
			}
		}
	})

	t.Run("WithoutATerminalPrintsTheHoldsAndFails", func(t *testing.T) {
		// Given a held run and no terminal
		f := newApproveFixture()

		// When approve runs with a yes on stdin
		out, err := runApprove(t, f, "y\n", false)

		// Then it shows the holds, asks nothing, and approves nothing
		var held *werror.WindsorError
		if !errors.As(err, &held) || !strings.Contains(held.Remediation, "windsor approve prod-7k2fd") {
			t.Fatalf("expected the command in the hint, got %v", err)
		}
		if !strings.Contains(out, "PersistentVolumeClaim/postgres-1") || strings.Contains(out, "[y/N]") {
			t.Errorf("expected the holds and no question, got:\n%s", out)
		}
		if len(f.approved) != 0 {
			t.Errorf("expected no approval, got %v", f.approved)
		}
	})

	t.Run("RunWithNoHoldsApprovesNothing", func(t *testing.T) {
		// Given a held run with no holds
		f := newApproveFixture()
		f.run.Holds = nil

		// When approve runs
		out, err := runApprove(t, f, "y\n", true)

		// Then windsor reports it and asks nothing
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if !strings.Contains(out, "has no holds") || len(f.approved) != 0 {
			t.Errorf("unexpected result: %q %v", out, f.approved)
		}
	})

	t.Run("RunThatIsNotHeldApprovesNothing", func(t *testing.T) {
		// Given an applied run
		f := newApproveFixture()
		f.run.Phase = "Applied"

		// When approve runs
		out, err := runApprove(t, f, "y\n", true)

		// Then windsor reports the phase and asks nothing
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if !strings.Contains(out, `Its phase is "Applied"`) || len(f.approved) != 0 {
			t.Errorf("unexpected result: %q %v", out, f.approved)
		}
	})

	t.Run("RunThatDoesNotExistFails", func(t *testing.T) {
		// Given a cluster without the run
		f := newApproveFixture()
		f.manager.GetRunFunc = func(string) (kubernetes.Run, error) { return kubernetes.Run{}, kubernetes.ErrRunNotFound }

		// When approve runs
		_, err := runApprove(t, f, "y\n", true)

		// Then the error names the run
		if err == nil || !strings.Contains(err.Error(), `run "prod-7k2fd" not found`) {
			t.Errorf("expected a not-found error, got %v", err)
		}
	})

	t.Run("PlanThatChangedAfterTheHoldsWereShownApprovesNothing", func(t *testing.T) {
		// Given a run whose plan digest changes before the answer
		f := newApproveFixture()
		reads := 0
		f.manager.GetRunFunc = func(string) (kubernetes.Run, error) {
			reads++
			run := f.run
			if reads > 1 {
				run.PlanDigest = "sha256:" + strings.Repeat("b", 64)
			}
			return run, nil
		}

		// When the user answers yes
		_, err := runApprove(t, f, "y\n", true)

		// Then windsor refuses and creates nothing
		if err == nil || !strings.Contains(err.Error(), "changed after windsor showed it") {
			t.Fatalf("expected a changed-plan error, got %v", err)
		}
		if len(f.approved) != 0 {
			t.Errorf("expected no approval, got %v", f.approved)
		}
	})
}
