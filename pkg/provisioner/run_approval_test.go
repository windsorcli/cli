// The run_approval_test package tests the methods of the Provisioner for a held run.

package provisioner_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProvisioner_ReadRun(t *testing.T) {
	t.Run("RemovesControlCharactersFromTheHoldText", func(t *testing.T) {
		// Given a hold text with a terminal escape and a line break
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.GetRunFunc = func(string) (kubernetes.Run, error) {
			return kubernetes.Run{Holds: []kubernetes.RunHold{{Message: "one\x1b[2J\ntwo", Name: "a\rb"}}}, nil
		}
		p := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When the run is read
		run, err := p.ReadRun("prod-7k2fd")

		// Then the text has no control characters
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if h := run.Holds[0]; strings.ContainsAny(h.Message+h.Name, "\x1b\n\r") {
			t.Errorf("expected clean text, got %q %q", h.Message, h.Name)
		}
	})

	t.Run("ExplainsAClusterThatDoesNotAnswer", func(t *testing.T) {
		// Given a cluster that does not answer
		mocks := setupProvisionerMocks(t)
		cause := errors.New("connection refused")
		mocks.KubernetesManager.GetRunFunc = func(string) (kubernetes.Run, error) { return kubernetes.Run{}, cause }
		p := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When the run is read
		_, err := p.ReadRun("prod-7k2fd")

		// Then the error keeps the cause
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "cannot read the cluster") {
			t.Errorf("expected a wrapped cluster error, got %v", err)
		}
	})
}

func TestProvisioner_ApproveRun(t *testing.T) {
	t.Run("RefusesARunThatIsNoLongerHeld", func(t *testing.T) {
		// Given a run that was superseded after the user saw it
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.GetRunFunc = func(string) (kubernetes.Run, error) {
			return kubernetes.Run{Phase: "Superseded", PlanDigest: "sha256:abc"}, nil
		}
		mocks.KubernetesManager.CreateApprovalFunc = func(string, string) (string, error) {
			t.Error("expected no approval")
			return "", nil
		}
		p := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When the shown run is approved
		_, err := p.ApproveRun(kubernetes.Run{Name: "prod-7k2fd", Phase: kubernetes.RunPhaseHeld, PlanDigest: "sha256:abc"})

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "no longer held") {
			t.Errorf("expected a no-longer-held error, got %v", err)
		}
	})

	t.Run("RefusesHoldsThatTheUserDidNotSee", func(t *testing.T) {
		// Given a run with one more hold and the same plan digest
		mocks := setupProvisionerMocks(t)
		first := kubernetes.RunHold{Reason: kubernetes.HoldReasonDeleteNotShown, Kind: "Namespace", Name: "a"}
		second := kubernetes.RunHold{Reason: kubernetes.HoldReasonDeleteNotShown, Kind: "Namespace", Name: "b"}
		shown := kubernetes.Run{Name: "prod-7k2fd", Phase: kubernetes.RunPhaseHeld, PlanDigest: "sha256:abc", Holds: []kubernetes.RunHold{first}}
		mocks.KubernetesManager.GetRunFunc = func(string) (kubernetes.Run, error) {
			current := shown
			current.Holds = []kubernetes.RunHold{first, second}
			return current, nil
		}
		mocks.KubernetesManager.CreateApprovalFunc = func(string, string) (string, error) {
			t.Error("expected no approval")
			return "", nil
		}
		p := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When the shown run is approved
		_, err := p.ApproveRun(shown)

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "holds of run") {
			t.Errorf("expected a changed-holds error, got %v", err)
		}
	})

	t.Run("ReportsARefusedCreate", func(t *testing.T) {
		// Given a cluster that refuses the Approval
		mocks := setupProvisionerMocks(t)
		shown := kubernetes.Run{Name: "prod-7k2fd", Phase: kubernetes.RunPhaseHeld, PlanDigest: "sha256:abc"}
		mocks.KubernetesManager.GetRunFunc = func(string) (kubernetes.Run, error) { return shown, nil }
		cause := errors.New("approvals is forbidden")
		mocks.KubernetesManager.CreateApprovalFunc = func(string, string) (string, error) { return "", cause }
		p := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When the run is approved
		_, err := p.ApproveRun(shown)

		// Then the error keeps the cause
		if !errors.Is(err, cause) {
			t.Errorf("expected the refusal, got %v", err)
		}
	})
}
