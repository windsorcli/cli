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
		"It reads that file only in a trusted project. " +
		"The command fails when another key signed the bundle. " +
		"When there is no trusted key, compare the fingerprint in the report with the trust sheet.\n\n" +
		"The command refuses a bundle with no signature. --allow-unsigned accepts one for this run. " +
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
			recorded, err := recordedKey(cmd)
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

// recordedKey returns the trusted key of the current context, or an empty text when there is no project or no key.
// It ignores a project that is not trusted, because the disk with the bundle can also have a project
// and a key that an attacker chose.
func recordedKey(cmd *cobra.Command) (string, error) {
	sh := shell.NewDefaultShell()
	if !sh.HasProjectRoot() {
		return "", nil
	}
	if err := sh.CheckTrustedDirectory(); err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), "warning: windsor did not look for a trusted key in this project, "+
			"because you did not trust its directory")
		return "", nil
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
		return "", werror.Wrap(err, "failed to find the directory of the context")
	}
	return airgap.ReadTrustedKey(directory)
}

func init() {
	bundleInspectCmd.Flags().String("trust-key", "", "Fingerprint of the key that must have signed the bundle, from the trust sheet")
	bundleInspectCmd.Flags().Bool("allow-unsigned", false, "Accept a bundle with no signature for this run")
	bundleCmd.AddCommand(bundleInspectCmd)
}
