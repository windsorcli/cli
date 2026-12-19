// The up command brings up the local workstation environment.
// It prints the deferred work that needs elevation when it cannot do that work itself.

package cmd

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/provisioner/stacklock"
	"github.com/windsorcli/cli/pkg/runtime/tools"
	"github.com/windsorcli/cli/pkg/workstation"
)

var (
	upVmDriver  string
	upPlatform  string
	upBlueprint string
	upSetFlags  []string
	upTo        string
	upContinue  bool
)

// upCmd brings up the local workstation environment.
// It builds the flag overrides with the same rules as init.
// It requests all tool requirements, because up starts the container runtime, applies terraform, resolves secrets and can log in to AKS.
// When --set is given, it saves the config again before the workstation check, so that a context without a workstation also gets the values.
// After the Up step, it generates the blueprint again with the terraform outputs.
// An unresolved expression then fails by name, and raw ${...} text does not reach Flux.
// With --to, it checks the name first and stops after the named item. A stopped run prints no post-run messages.
// With --continue, it skips the components that the stopped run finished.
// It prints the post-run messages as a summary at the end.
var upCmd = &cobra.Command{
	Use:   "up",
	Short: "Bring up the local workstation environment.",
	Long: `Start the workstation VM, run Terraform components, then install the Flux blueprint. Workstation contexts only — for non-workstation contexts, use 'windsor apply'. If the current context has no workstation, up exits with a hint and does no work.

Waits until every kustomization is Ready. Up fails when a kustomization fails: a BuildFailed or ArtifactFailed condition, or a failed HelmRelease. Up also fails when a kustomization is still in progress at the end of the wait. If the blueprint declares post-run notes, up gives a warning for a kustomization in progress, and does not fail.

If any host-side network or DNS configuration was deferred (because it requires sudo / elevation), up prints a follow-up command as the last section of its output.

Pass --to to stop after a terraform component or kustomization. Run 'windsor up --continue' to resume.`,
	Example: `# Bring up the workstation
windsor up

# Override an inline config value at startup
windsor up --set cluster.workers.count=3

# Initialize and bring up with a specific blueprint
windsor up --blueprint=ghcr.io/myorg/blueprint:v1.0.0

# Stop after the cluster component, then continue
windsor up --to cluster
windsor up --continue`,
	Annotations: map[string]string{
		migrationNoticeAnnotation: "true",
		"docs.seealso":            "[`down`](down.md), [`apply`](apply.md), [`destroy`](destroy.md)",
		"docs.source":             "cmd/up.go",
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		started := time.Now()
		var opts []*project.Project
		if overridesVal := cmd.Context().Value(projectOverridesKey); overridesVal != nil {
			opts = []*project.Project{overridesVal.(*project.Project)}
		}

		proj := project.NewProject("", opts...)

		proj.Runtime.Shell.SetVerbosity(verbose)

		if err := proj.Runtime.Shell.CheckTrustedDirectory(); err != nil {
			return werror.New("not in a trusted directory", trustDirectoryHint, err)
		}

		flagOverrides, err := buildUpFlagOverrides()
		if err != nil {
			return err
		}

		if err := proj.Configure(flagOverrides); err != nil {
			return err
		}

		if err := proj.Runtime.ConfigHandler.ValidateContextValues(); err != nil {
			return werror.Wrap(err, "invalid configuration")
		}

		blueprintURL, err := resolveBlueprintURL(cmd.Context(), upBlueprint, upPlatform, proj.Runtime.ContextName, proj.Runtime.TemplateRoot, false, proj.Composer.ArtifactBuilder)
		if err != nil {
			return err
		}

		proj.SetToolRequirements(tools.AllRequirements())
		proj.Composer.BlueprintHandler.SetPinSourceDigests(true)
		if err := proj.Initialize(false, blueprintURL...); err != nil {
			return err
		}

		plan, err := proj.PlanRun("up", upTo, upContinue)
		if err != nil {
			return err
		}

		if len(upSetFlags) > 0 {
			if err := proj.Runtime.SaveConfig(true); err != nil {
				return werror.Wrap(err, "failed to save configuration")
			}
		}

		if proj.Workstation == nil {
			fmt.Fprintln(os.Stderr, "windsor up needs a workstation. Run 'windsor bootstrap' to build a new environment, or 'windsor apply' to apply changes to an existing one.")
			return nil
		}

		if err := requireCloudAuth(cmd, proj); err != nil {
			return err
		}

		var halted, stopped bool
		var postRunMessages []blueprintv1alpha1.Message
		if err := stacklock.With(cmd.Context(), proj.Runtime, "up", lockTimeout, func() error {
			if err := checkSecretsBeforeApply(proj, plan); err != nil {
				return err
			}
			_, h, err := proj.Up(cmd.Context())
			if err != nil {
				return err
			}
			halted = h
			if halted {
				return nil
			}

			if plan.Stops() && !plan.Install {
				stopped, err = finishPartialRun(os.Stderr, proj, plan, proj.Composer.BlueprintHandler.Generate())
				return err
			}

			blueprint, err := proj.Composer.BlueprintHandler.GenerateResolved()
			if err != nil {
				return werror.Wrap(err, "error resolving blueprint substitutions")
			}

			if !plan.Stops() {
				postRunMessages = blueprint.Messages
			}

			if err := warnNotReady(os.Stderr, proj.Provisioner.Install(cmd.Context(), plan.InstallBlueprint(blueprint), false), postRunMessages); err != nil {
				return werror.Wrap(err, "error installing blueprint")
			}
			stopped, err = finishPartialRun(os.Stderr, proj, plan, blueprint)
			return err
		}); err != nil {
			return err
		}

		if !halted && !stopped {
			fmt.Fprintf(os.Stderr, "Windsor environment set up successfully in %s.\n", presenter.FormatDuration(time.Since(started)))
		}
		printPostRunMessages(os.Stderr, postRunMessages)
		printDeferredWork(os.Stderr, proj.Workstation.DeferredWork(), runtime.GOOS)
		return nil
	},
}

// checkSecretsBeforeApply resolves the secrets that the install step of the run needs, before the
// first terraform apply. A run that stops before the install step needs none. It returns an error
// that holds the output of the secrets provider when a lookup fails.
func checkSecretsBeforeApply(proj *project.Project, plan *provisioner.RunPlan) error {
	if plan != nil && !plan.Install {
		return nil
	}
	bp := proj.Composer.BlueprintHandler.Generate()
	if err := proj.Provisioner.CheckSecrets(plan.InstallBlueprint(bp)); err != nil {
		return werror.Wrap(err, "error resolving secrets")
	}
	return nil
}

// printDeferredWork prints the items Up skipped because they need elevation, as the last section
// of the run. The header is "Action required" when any item is required, and "Next steps" otherwise.
// A required item renders as a halt sentence ending "then re-run 'windsor up'" and folds in the
// first unfolded optional item with the same command. Every other optional item renders as its
// own outcome sentence. goos selects "(Administrator PowerShell)" on windows and "(asks for sudo)"
// elsewhere. Empty items print nothing.
func printDeferredWork(w io.Writer, items []workstation.DeferredWorkItem, goos string) {
	if len(items) == 0 {
		return
	}
	paren := "(asks for sudo)"
	if goos == "windows" {
		paren = "(Administrator PowerShell)"
	}
	title := "Next steps"
	for _, item := range items {
		if item.Required {
			title = "Action required"
			break
		}
	}
	printSectionHeader(w, title)
	folded := make(map[int]bool)
	for _, item := range items {
		if !item.Required {
			continue
		}
		outcome := ""
		for j, other := range items {
			if !other.Required && !folded[j] && other.Command == item.Command && other.Outcome != "" {
				outcome = other.Outcome
				folded[j] = true
				break
			}
		}
		if outcome != "" {
			fmt.Fprintf(w, "Run '%s' %s to %s, then re-run 'windsor up'.\n", item.Command, paren, outcome)
		} else {
			fmt.Fprintf(w, "Run '%s' %s, then re-run 'windsor up'.\n", item.Command, paren)
		}
	}
	for j, item := range items {
		if !item.Required && !folded[j] {
			fmt.Fprintf(w, "Run '%s' %s to %s.\n", item.Command, paren, item.Outcome)
		}
	}
}

// buildUpFlagOverrides builds the config override map from the flags of up.
// It shares the workstation flag mapping with windsor init through applyWorkstationFlagOverrides.
// It returns an error for a malformed --set entry.
func buildUpFlagOverrides() (map[string]any, error) {
	overrides := make(map[string]any)
	applyWorkstationFlagOverrides(overrides, upVmDriver, upPlatform)
	for _, setFlag := range upSetFlags {
		parts := strings.SplitN(setFlag, "=", 2)
		if len(parts) != 2 {
			return nil, werror.New(fmt.Sprintf("invalid --set format: %s", setFlag), setFormatHint, nil)
		}
		overrides[parts[0]] = parts[1]
	}
	return overrides, nil
}

// init registers the up command and its flags with the root command.
func init() {
	addDeprecatedWaitFlag(upCmd)
	upCmd.Flags().StringVar(&upVmDriver, "vm-driver", "", "VM driver: colima, colima-incus, docker-desktop, docker.")
	upCmd.Flags().StringVar(&upPlatform, "platform", "", "Target platform: none, docker, incus, metal, hetzner, aws, azure, gcp, hyperv, vsphere, proxmox, nutanix.")
	upCmd.Flags().StringVar(&upBlueprint, "blueprint", "", "Blueprint OCI reference or local path.")
	addPartialRunFlags(upCmd.Flags(), &upTo, &upContinue)
	upCmd.Flags().StringSliceVar(&upSetFlags, "set", []string{}, "Override config values, e.g. --set dns.enabled=false. May be repeated.")
	rootCmd.AddCommand(upCmd)
}
