package cmd_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	cliCmd "github.com/windsorcli/cli/cmd"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestShowSchemaCmd(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"cluster": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"token": map[string]any{"type": "string", "sensitive": true, "default": "hunter2"},
				},
			},
		},
	}

	runCmd := func(t *testing.T, mocks *ShowMocks, args ...string) (string, string, error) {
		t.Helper()
		t.Cleanup(func() {
			_ = cliCmd.ShowSchemaCmd.Flags().Set("json", "false")
		})
		cmd := &cobra.Command{
			Use:           "schema [path]",
			Args:          cliCmd.ShowSchemaCmd.Args,
			RunE:          cliCmd.ShowSchemaCmd.RunE,
			SilenceUsage:  true,
			SilenceErrors: true,
		}
		cliCmd.ShowSchemaCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler
		proj := project.NewProject("", &project.Project{Runtime: mocks.Runtime, Composer: comp})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		cmd.SetArgs(args)

		oldStdout, oldStderr := os.Stdout, os.Stderr
		rStdout, wStdout, _ := os.Pipe()
		rStderr, wStderr, _ := os.Pipe()
		os.Stdout, os.Stderr = wStdout, wStderr
		err := cmd.Execute()
		wStdout.Close()
		wStderr.Close()
		os.Stdout, os.Stderr = oldStdout, oldStderr
		stdout, _ := io.ReadAll(rStdout)
		stderr, _ := io.ReadAll(rStderr)
		return string(stdout), string(stderr), err
	}

	setup := func(t *testing.T, loaded map[string]any) *ShowMocks {
		t.Helper()
		mocks := setupShowTest(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetSchemaFunc = func() map[string]any { return loaded }
		return mocks
	}

	t.Run("PrintsOneLevelAsYAML", func(t *testing.T) {
		// Given a blueprint with a schema
		mocks := setup(t, schema)

		// When the command runs with no path
		stdout, _, err := runCmd(t, mocks)

		// Then the top level keys print without the keys below them
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if !strings.Contains(stdout, "cluster:") || strings.Contains(stdout, "token") || strings.Contains(stdout, "path:") {
			t.Errorf("unexpected output: %s", stdout)
		}
	})

	t.Run("PrintsPathAsJSONWithoutSensitiveDefault", func(t *testing.T) {
		// Given a sensitive key with a default
		mocks := setup(t, schema)

		// When the command runs with a path and --json
		stdout, _, err := runCmd(t, mocks, "cluster", "--json")

		// Then the output names the path and omits the default
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("expected JSON, got %v: %s", err, stdout)
		}
		if out["path"] != "cluster" || out["properties"] == nil || strings.Contains(stdout, "hunter2") {
			t.Errorf("unexpected output: %s", stdout)
		}
	})

	t.Run("FailsOnUnknownPath", func(t *testing.T) {
		// Given a path that the schema does not declare
		mocks := setup(t, schema)

		// When the command runs
		stdout, _, err := runCmd(t, mocks, "cluster.nope")

		// Then it fails and prints nothing
		if err == nil || !strings.Contains(err.Error(), "cluster.nope") || stdout != "" {
			t.Errorf("expected an error for the path, got %v and %q", err, stdout)
		}
	})

	t.Run("PrintsSchemaWithWarningWhenCompositionFails", func(t *testing.T) {
		// Given a composition that fails after the schema loads
		mocks := setup(t, schema)
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error { return fmt.Errorf("bad value") }

		// When the command runs
		stdout, stderr, err := runCmd(t, mocks)

		// Then the schema prints and the error is a warning
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if !strings.Contains(stdout, "cluster:") || !strings.Contains(stderr, "bad value") {
			t.Errorf("unexpected output %q and warning %q", stdout, stderr)
		}
	})

	t.Run("FailsWhenNoSchemaLoads", func(t *testing.T) {
		// Given a blueprint without a schema
		mocks := setup(t, nil)

		// When the command runs
		_, _, err := runCmd(t, mocks)

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "no schema") {
			t.Errorf("expected a no schema error, got %v", err)
		}
	})

	t.Run("RejectsSecondPath", func(t *testing.T) {
		// Given two paths
		mocks := setup(t, schema)

		// When the command runs
		_, _, err := runCmd(t, mocks, "cluster", "token")

		// Then it fails
		if err == nil {
			t.Error("expected an argument error")
		}
	})
}
