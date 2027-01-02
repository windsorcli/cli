// The bundle command packs the blueprint into a .tar.gz archive.
// With --air-gap, it writes a directory with the artifacts of the context in place of the archive.

package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/runtime"
)

var bundleAirGap bool
var bundleArch string

// bundleCmd represents the bundle command
var bundleCmd = &cobra.Command{
	Use:   "bundle",
	Short: "Bundle the blueprint into a .tar.gz archive.",
	Long: `Bundle the current blueprint into a .tar.gz archive for sharing or offline deployment.

Uses metadata.yaml ('name', 'version') to derive the output filename when --tag is not given. If neither is set, --tag is required.

When --output is a directory, the filename is derived from the tag.

Before it bundles, the command warns about kustomization paths and components that the project lacks, and about kustomize directories under contexts/. Manifests belong in <project>/kustomize/. It also warns when a facet ConfigMap reads project files, because the archive does not include them.

The archive holds artifact-manifest.cdx.json, a CycloneDX BOM of the charts and images of the blueprint and its oci:// sources. The command pulls each uncached source. It reads the digest of each tag with no digest from its registry or Helm repository. It reads from the original registries, and not from the mirrors in registries. It does not use a cached source that another command pulled from a mirror.

With --air-gap, the command writes a directory in place of the archive. The directory holds the images and the blueprints of the current context in an OCI image layout, for a site with no internet. The file bundle.cdx.json lists each artifact and each file with its digest. The command stops when the directory is not empty, and when the blueprint names an image digest that no artifact tag lists. No command can install from this directory yet.`,
	Example: `# Bundle using metadata.yaml for name/version, into the current directory
windsor bundle

# Explicit tag, auto-generated filename
windsor bundle -t myapp:v1.0.0

# Explicit tag, explicit output path
windsor bundle -t myapp:v1.0.0 -o ./dist/myapp-v1.0.0.tar.gz

# Tag set, output is a directory (filename auto-generated)
windsor bundle -t myapp:v1.0.0 -o ./dist/

# Directory for a site with no internet
windsor bundle --air-gap -o ./prod-v1.4.0

# The same, for a cluster with amd64 and arm64 nodes
windsor bundle --air-gap --arch all -o ./prod-v1.4.0`,
	Annotations: map[string]string{
		"docs.seealso": "[Metadata reference](../metadata.md)\n" +
			"[`push`](push.md), [`show artifacts`](show-artifacts.md)",
		"docs.source": "cmd/bundle.go",
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if bundleAirGap {
			return runBundleAirGap(cmd)
		}
		if bundleArch != "" {
			return werror.New("--arch has no effect without --air-gap.", "Add --air-gap, or remove --arch.", nil)
		}

		var rtOpts []*runtime.Runtime
		if overridesVal := cmd.Context().Value(runtimeOverridesKey); overridesVal != nil {
			rtOpts = []*runtime.Runtime{overridesVal.(*runtime.Runtime)}
		}

		rt := runtime.NewRuntime(rtOpts...)

		var opts []*composer.Composer
		if overridesVal := cmd.Context().Value(composerOverridesKey); overridesVal != nil {
			opts = []*composer.Composer{overridesVal.(*composer.Composer)}
		}

		comp := composer.NewComposer(rt, opts...)

		for _, notice := range comp.UseOriginalRegistries() {
			fmt.Fprintln(os.Stderr, notice)
		}

		tag, _ := cmd.Flags().GetString("tag")
		outputPath, _ := cmd.Flags().GetString("output")

		warnings, composeErr := comp.CheckBundle()
		for _, w := range warnings {
			fmt.Fprintf(os.Stderr, "warning: %s\n", w)
		}
		if composeErr != nil && verbose {
			fmt.Fprintf(os.Stderr, "skipped bundle check: %v\n", composeErr)
		}

		actualOutputPath, err := comp.Bundle(outputPath, tag)
		if err != nil {
			return werror.Wrap(err, "failed to bundle artifacts")
		}

		fmt.Printf("Blueprint bundled successfully: %s\n", actualOutputPath)

		return nil
	},
}

// runBundleAirGap writes an air gap bundle of the current context to the directory in -o.
// It selects the original registries before it composes, because composition pulls the blueprints.
// It checks the directory and prints the CPU type before the first download.
func runBundleAirGap(cmd *cobra.Command) error {
	if cmd.Flags().Changed("tag") {
		return werror.New("--tag has no effect with --air-gap.", "Remove --tag.", nil)
	}
	directory, _ := cmd.Flags().GetString("output")
	if !cmd.Flags().Changed("output") || directory == "" {
		return werror.New("--air-gap needs a directory to write.", "Set -o to a new directory.", nil)
	}
	proj, err := configureProject(cmd)
	if err != nil {
		return err
	}
	for _, notice := range proj.Composer.UseOriginalRegistries() {
		fmt.Fprintln(os.Stderr, notice)
	}
	if err := airgap.CheckBundleDirectory(directory); err != nil {
		return err
	}
	choice, err := proj.Composer.ChooseArchitecture(bundleArch)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Building the bundle for %s, %s.\n", strings.Join(choice.Architectures(), " and "), choice.Reason)

	result, err := listArtifacts(proj, inventory.Options{NoDestinations: true})
	if err != nil {
		return err
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	ctx, release := cancelOnInterrupt(cmd.Context())
	defer release()
	var bundle *airgap.Bundle
	err = presenter.Track(ctx, "bundle:save", "Saving the artifacts", func(ctx context.Context) error {
		bundle, err = proj.Composer.BundleAirGap(ctx, result, directory, choice)
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			return werror.New("An interrupt stopped the command before the bundle was complete.", "Run the command again.", err)
		}
		return err
	}
	fmt.Print(bundleSummary(directory, bundle))
	return nil
}

// cancelOnInterrupt returns a context that the first Ctrl-C or SIGTERM cancels, so that the caller can remove its
// files. A second signal ends the process, for a cleanup that hangs. Call the returned function to stop the watch.
func cancelOnInterrupt(ctx context.Context) (context.Context, func()) {
	unguard := presenter.GuardInterrupts()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, func() {
		stop()
		unguard()
	}
}

// bundleSummary returns the lines that tell what the bundle in directory has, and which parts it does not have.
func bundleSummary(directory string, bundle *airgap.Bundle) string {
	saved := make(map[inventory.Kind]int)
	for _, artifact := range bundle.Artifacts {
		saved[artifact.Entry.Kind]++
	}
	var counts []string
	for _, kind := range []inventory.Kind{inventory.KindImage, inventory.KindChart, inventory.KindBlueprint} {
		if saved[kind] > 0 {
			counts = append(counts, fmt.Sprintf("%s: %d", kind, saved[kind]))
		}
	}
	summary := fmt.Sprintf("Wrote %s to %s (%s).\n", humanize.Bytes(uint64(bundle.Size)), directory, strings.Join(counts, ", ")) // #nosec G115 -- a size is never negative
	if len(bundle.Missing) > 0 {
		summary += "The bundle does not have these artifacts of the context:\n"
		for _, entry := range bundle.Missing {
			summary += fmt.Sprintf("  %s %s\n", entry.Kind, entry.Upstream())
		}
	}
	return summary + "The bundle does not have the tools, the Terraform providers, the context files, or a boot image. " +
		"No command can install from it yet.\n"
}

// init registers the bundle command and its flags with the root command.
func init() {
	rootCmd.AddCommand(bundleCmd)
	bundleCmd.Flags().StringP("output", "o", ".", "Output path for the archive. May be a file or a directory. With --air-gap, a new directory, which is required.")
	bundleCmd.Flags().StringP("tag", "t", "", "Tag in 'name:version' form. Required when metadata.yaml lacks name or version.")
	bundleCmd.Flags().BoolVar(&bundleAirGap, "air-gap", false, "Write a directory with the images and the blueprints of the context, for a site with no internet.")
	bundleCmd.Flags().StringVar(&bundleArch, "arch", "", "CPU type of the cluster with --air-gap: amd64, arm64 or all. The platform sets the default.")
}
