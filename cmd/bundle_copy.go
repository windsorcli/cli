package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/pkg/composer/airgap"
)

var bundleCopyCmd = &cobra.Command{
	Use:   "copy <directory>",
	Short: "Copy an air-gapped bundle to a registry",
	Long: "Copy the images, charts, and blueprints of an air-gapped bundle to the registries of the context. " +
		"Images and blueprints go to the registries endpoints, and charts go to charts.registry. " +
		"With --to, everything goes to one registry, and the command needs no project. " +
		"Each artifact keeps the digest that it has in the bundle. " +
		"The command stops when a tag in the registry has an image or a blueprint for another architecture. " +
		"Run the command again after a break: it skips what the registry has.",
	Example: `# Fill the registries of the context
windsor bundle copy ./bundle

# Fill one registry from a machine with no project
windsor bundle copy ./bundle --to registry.example.com/windsor`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	Annotations: map[string]string{
		"docs.seealso": "[`bundle`](bundle.md), [`bundle inspect`](bundle-inspect.md), [`show artifacts`](show-artifacts.md)",
		"docs.source":  "cmd/bundle_copy.go",
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		copier, err := newBundleCopier(cmd)
		if err != nil {
			return err
		}
		defer presenter.GuardInterrupts()()
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		context.AfterFunc(ctx, stop)

		var summary *airgap.CopySummary
		if err := presenter.Track(ctx, "bundle:copy", "Copying the bundle", func(ctx context.Context) error {
			summary, err = copier.Copy(ctx, args[0])
			return err
		}); err != nil {
			return err
		}
		fmt.Print(summary)
		return nil
	},
}

// newBundleCopier returns the copier for --to, or for the registries of the context when --to is not set.
func newBundleCopier(cmd *cobra.Command) (*airgap.Copier, error) {
	if cmd.Flags().Changed("to") {
		registry, err := cmd.Flags().GetString("to")
		if err != nil {
			return nil, err
		}
		return airgap.NewCopierTo(registry)
	}
	proj, err := configureProject(cmd)
	if err != nil {
		return nil, err
	}
	return airgap.NewCopier(proj.Runtime)
}

func init() {
	bundleCopyCmd.Flags().String("to", "", "Copy everything to this registry, a host with an optional path")
	bundleCmd.AddCommand(bundleCopyCmd)
}
