// The show_status_test package tests the show status command.
// It covers the JSON contract, the text table and errors from the cluster.

package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	cliCmd "github.com/windsorcli/cli/cmd"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
)

// =============================================================================
// Test Setup
// =============================================================================

// runShowStatus runs show status against a manager that returns statuses or err. It returns the
// captured stdout and the command error.
func runShowStatus(t *testing.T, jsonOutput bool, statuses []kubernetes.ComponentStatus, readErr error) (string, error) {
	t.Helper()
	mocks := setupShowTest(t)

	comp := composer.NewComposer(mocks.Runtime)
	comp.BlueprintHandler = mocks.BlueprintHandler

	manager := kubernetes.NewMockKubernetesManager()
	manager.GetComponentStatusesFunc = func([]blueprintv1alpha1.Kustomization) ([]kubernetes.ComponentStatus, error) {
		return statuses, readErr
	}
	proj := project.NewProject("", &project.Project{
		Runtime:     mocks.Runtime,
		Composer:    comp,
		Provisioner: provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: manager}),
	})

	*cliCmd.ShowStatusJSON = jsonOutput
	t.Cleanup(func() { *cliCmd.ShowStatusJSON = false })

	text := new(bytes.Buffer)
	cmd := &cobra.Command{Use: "status", RunE: cliCmd.ShowStatusCmd.RunE, SilenceUsage: true, SilenceErrors: true}
	cmd.SetOut(text)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{})
	cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	original := os.Stdout
	os.Stdout = w
	captured := make(chan []byte)
	go func() {
		out, _ := io.ReadAll(r)
		captured <- out
	}()

	runErr := cmd.Execute()

	w.Close()
	os.Stdout = original
	return string(<-captured) + text.String(), runErr
}

func showStatusFixture() []kubernetes.ComponentStatus {
	return []kubernetes.ComponentStatus{
		{Name: "pki", Layer: "flux", Reason: "HealthCheckFailed", Message: "Deployment/system-pki/cert-manager is not ready.", Namespace: "system-pki"},
		{Name: "dns", Layer: "flux", Reason: "DependencyNotReady", Message: "Waits for pki.", Namespace: "system-dns"},
		{Name: "policy", Layer: "flux", Ready: true, Namespace: "system-policy"},
	}
}

// =============================================================================
// Test Cases
// =============================================================================

func TestShowStatusCmd(t *testing.T) {
	t.Run("JSONOutputKeepsTheContract", func(t *testing.T) {
		// Given three components
		// When show status --json runs
		out, err := runShowStatus(t, true, showStatusFixture(), nil)

		// Then the output matches the golden file
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		golden, err := os.ReadFile("testdata/show_status.golden.json")
		if err != nil {
			t.Fatalf("read golden file: %v", err)
		}
		want := strings.ReplaceAll(string(golden), "\r\n", "\n")
		if strings.TrimSpace(out) != strings.TrimSpace(want) {
			t.Errorf("output does not match the golden file:\n%s", out)
		}
	})

	t.Run("TextOutputListsReasons", func(t *testing.T) {
		// Given three components
		// When show status runs
		out, err := runShowStatus(t, false, showStatusFixture(), nil)

		// Then the table names each reason and the dependency
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, want := range []string{"NAME", "REASON", "HealthCheckFailed: Deployment/system-pki", "DependencyNotReady: Waits for pki.", "true"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
		}
	})

	t.Run("JSONOutputWithoutComponentsIsAnEmptyList", func(t *testing.T) {
		// Given no components
		// When show status --json runs
		out, err := runShowStatus(t, true, []kubernetes.ComponentStatus{}, nil)

		// Then components is an empty list
		if err != nil || !strings.Contains(out, `"components": []`) {
			t.Errorf("got %q, err %v", out, err)
		}
	})

	t.Run("FailsWhenTheClusterCannotBeRead", func(t *testing.T) {
		// Given a cluster that refuses connections
		// When show status runs
		_, err := runShowStatus(t, false, nil, errors.New("connection refused"))

		// Then it fails with a clear message
		if err == nil || !strings.Contains(err.Error(), "cannot read the cluster") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("IsRegisteredUnderShow", func(t *testing.T) {
		// When the show command is searched
		found, _, err := cliCmd.ShowCmd.Find([]string{"status"})

		// Then status is its subcommand
		if err != nil || found != cliCmd.ShowStatusCmd {
			t.Errorf("found %v, err %v", found, err)
		}
	})
}
