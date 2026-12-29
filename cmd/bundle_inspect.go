package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/debug"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

var bundleInspectCmd = &cobra.Command{
	Use:   "inspect <directory>",
	Short: "Check the signature and every file of an air-gapped bundle",
	Long: "Check the signature of an air-gapped bundle, then the size and SHA-256 digest of every file. " +
		"The command fails when a file is changed, missing or added, and names the file. " +
		"It needs no project and no network, and it writes nothing.\n\n" +
		"--trust-key gives the key fingerprint from the trust sheet. " +
		"Without it, the command uses the key that the context recorded in " + airgap.TrustedKeyName + ". " +
		"It reads that file only when the project directory itself is trusted, and is not inside the bundle. " +
		"Otherwise it uses the next project above, or the global context. " +
		"The command fails when another key signed the bundle. " +
		"When there is no trusted key, compare the fingerprint in the report with the trust sheet.\n\n" +
		"The command refuses a bundle with no signature. --allow-unsigned accepts one for this run, " +
		"but not with --trust-key or in a context with a recorded key. " +
		"No flag accepts a wrong signature or a changed file.",
	Example: `# Check a bundle with the fingerprint from the trust sheet
windsor bundle inspect ./bundle --trust-key SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU

# Check a bundle and compare the printed fingerprint with the trust sheet
windsor bundle inspect ./bundle

# Check the files of a bundle that has no signature
windsor bundle inspect ./bundle --allow-unsigned`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	Annotations: map[string]string{
		"docs.seealso": "[`bundle`](bundle.md), [`bundle copy`](bundle-copy.md)",
		"docs.source":  "cmd/bundle_inspect.go",
	},
	PersistentPreRunE: inspectPreflight,
	RunE: func(cmd *cobra.Command, args []string) error {
		var options airgap.InspectOptions
		options.TrustedKey, _ = cmd.Flags().GetString("trust-key")
		options.AllowUnsigned, _ = cmd.Flags().GetBool("allow-unsigned")
		if cmd.Flags().Changed("trust-key") {
			if options.TrustedKey == "" {
				return werror.New("--trust-key has no value", "Copy the key fingerprint from the trust sheet.", nil)
			}
		} else {
			recorded, err := recordedKey(cmd, args[0])
			if err != nil {
				return err
			}
			options.RecordedKey = recorded
		}
		defer presenter.GuardInterrupts()()
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		context.AfterFunc(ctx, stop)

		var report *airgap.Report
		if err := presenter.Track(ctx, "bundle:inspect", "Checking the bundle", func(ctx context.Context) error {
			var err error
			report, err = airgap.Inspect(ctx, args[0], options)
			return err
		}); err != nil {
			return err
		}
		fmt.Print(report)
		return nil
	},
}

// inspectPreflight prepares only the output of the command. It loads no project, because loading one can
// create the global project directory, and bundle inspect writes nothing.
func inspectPreflight(cmd *cobra.Command, args []string) error {
	ctx, err := outputContext(cmd)
	if err != nil {
		return err
	}
	debug.Init(debugFlag || os.Getenv("WINDSOR_DEBUG") == "true")
	cmd.SetContext(ctx)
	return nil
}

// recordedKey returns the trusted key of the current context for a check of bundle, or an empty text when there is
// no project or no key. It ignores a project that the user did not trust by its own directory, and a project inside
// the bundle, because an attacker can put a project and a key on the disk with the bundle. It then uses the next
// project above or the global project, so that such a project cannot hide the key that the user recorded there.
func recordedKey(cmd *cobra.Command, bundle string) (string, error) {
	sh := shell.NewDefaultShell()
	for found := sh.HasProjectRoot(); found; found = sh.LeaveProject() {
		reason := "the project directory is not in the list of trusted directories"
		if sh.CheckTrustedRoot() == nil {
			recorded, ignored, err := projectKey(sh, bundle)
			if err != nil || !ignored {
				return recorded, err
			}
			reason = "the project or its key file is inside the bundle"
		}
		fmt.Fprintln(cmd.ErrOrStderr(), "warning: windsor did not use a trusted key from this project, because "+reason)
	}
	return "", nil
}

// projectKey returns the trusted key of the current context in the project of sh. The ignored result is true when
// the project or the key file is inside bundle.
func projectKey(sh *shell.DefaultShell, bundle string) (recorded string, ignored bool, err error) {
	root, err := sh.GetProjectRoot()
	if err != nil {
		return "", false, werror.Wrap(err, "failed to find the project")
	}
	handler := config.NewConfigHandler(sh)
	name := contextFlag
	if name == "" {
		name = os.Getenv(contextOverrideEnvVar)
	}
	if name != "" {
		handler = handler.WithContext(name)
	}
	directory, err := handler.GetConfigRoot()
	if err != nil {
		return "", false, werror.Wrap(err, "failed to find the directory of the context")
	}
	return airgap.RecordedKey(bundle, root, directory)
}

func init() {
	bundleInspectCmd.Flags().String("trust-key", "", "Fingerprint of the key that must have signed the bundle, from the trust sheet")
	bundleInspectCmd.Flags().Bool("allow-unsigned", false, "Accept a bundle with no signature for this run")
	bundleCmd.AddCommand(bundleInspectCmd)
}
