// The bundle command packs the blueprint into a .tar.gz archive, or writes an air-gapped bundle for the context.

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
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/runtime"
)

// bundleCmd represents the bundle command
var bundleCmd = &cobra.Command{
	Use:   "bundle",
	Short: "Bundle the blueprint, or everything that an air-gapped site needs.",
	Long: `Bundle the current blueprint into a .tar.gz archive for sharing or offline deployment.

Uses metadata.yaml ('name', 'version') to derive the output filename when --tag is not given. If neither is set, --tag is required.

When --output is a directory, the filename is derived from the tag.

Before it bundles, the command warns about kustomization paths and components that the project lacks, and about kustomize directories under contexts/. Manifests belong in <project>/kustomize/. It also warns when a facet ConfigMap reads project files, because the archive does not include them.

The archive holds artifact-manifest.cdx.json, a CycloneDX BOM of the charts, images and files of the blueprint and its oci:// sources. The command pulls each uncached source. It reads the digest of each tag with no digest from its registry or Helm repository.

The BOM has the license that each image and chart declares in its annotations or labels. It has NOASSERTION for each artifact that declares none. When the command cannot read a license, it prints a warning and writes NOASSERTION.

With --air-gap, the command writes a directory for a site with no internet connection. The directory has the images, charts and blueprints of the current context in oci/, an OCI image layout. It also has the boot files, the values and blueprint of the context, a CycloneDX BOM, and windsor for each supported platform. The command writes the size and SHA-256 digest of each file to bundle.json, and prints the digest of bundle.json. A second run to the same directory downloads only the files that are missing or damaged. When an image, a chart or a blueprint has a new version, set --output to a new directory.

With --air-gap, the images are for the CPU architecture of the cluster. The command reads the architecture from the platform and the nodes of the context, and prints it with the reason. An image for one architecture has a different digest from the original multi-platform image. The command writes the new digests to the blueprints in the bundle. With --arch all, the bundle has every platform of each image, and all digests stay the same. An image that a chart or a file of the project names by digest also keeps every platform.

With --air-gap, the command also verifies the signature of each image against signers.yaml of the blueprint and its sources, and records the result in bundle.json. It stops when an image has no signature or a different signer, and names each such image. It checks the digest in the source registry, also when the bundle has only one architecture of the image. Ask the publisher about the signature first. With --allow-unverified, the command prints a warning for each such image, records the reason in bundle.json, and writes the bundle. An image that no list has does not stop the command, and its result is unlisted.

With --key, the command signs bundle.json and writes the signature to bundle.sigstore.json and the public key to cosign.pub. The key is a cosign private key file, or a KMS key with the prefix awskms://, gcpkms://, azurekms:// or hashivault://. COSIGN_PASSWORD has the password of a key file. When it is not set, the command asks for the password on a terminal. The command sends nothing to a public transparency log.

A build with --air-gap and no --key has no signature. The site can check the bundle for damage with windsor bundle inspect --allow-unsigned, but nothing proves who built it.

A signed build also writes trust-sheet.html next to the output directory. The sheet has the key fingerprint, the digest of bundle.json, and the digest of windsor for each platform. Send the sheet to the site by a different path than the disk.

With --air-gap, the command stops when values.yaml has a sensitive value in plain text, or when a context file has a URL with a password. It cannot find other secrets in blueprint.yaml, so do not write a secret there.`,
	Example: `# Bundle using metadata.yaml for name/version, into the current directory
windsor bundle

# Explicit tag, auto-generated filename
windsor bundle -t myapp:v1.0.0

# Explicit tag, explicit output path
windsor bundle -t myapp:v1.0.0 -o ./dist/myapp-v1.0.0.tar.gz

# Tag set, output is a directory (filename auto-generated)
windsor bundle -t myapp:v1.0.0 -o ./dist/

# Everything that an air-gapped site needs for the current context
windsor bundle --air-gap -o ./bundle

# The same bundle as one archive in parts that fit on a FAT32 disk
windsor bundle --air-gap -o ./bundle --archive --split 4GB

# A signed bundle and its trust sheet
windsor bundle --air-gap -o ./bundle --key cosign.key

# A bundle with images whose signature windsor cannot verify
windsor bundle --air-gap -o ./bundle --allow-unverified

# Images for every architecture, for a cluster with amd64 and arm64 nodes
windsor bundle --air-gap -o ./bundle --arch all

# Air-gapped bundle from a development build of windsor
windsor bundle --air-gap -o ./bundle --bin ./dist/bin`,
	Annotations: map[string]string{
		"docs.seealso": "[Metadata reference](../metadata.md), [Signers reference](../signers.md)\n" +
			"[`bundle copy`](bundle-copy.md), [`bundle inspect`](bundle-inspect.md), [`check signers`](check-signers.md), [`push`](push.md), [`show artifacts`](show-artifacts.md)",
		"docs.source": "cmd/bundle.go",
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkBundleFlags(cmd); err != nil {
			return err
		}
		if airGap, _ := cmd.Flags().GetBool("air-gap"); airGap {
			return bundleAirGap(cmd)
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

// checkBundleFlags fails when the flags of the command do not go together.
func checkBundleFlags(cmd *cobra.Command) error {
	flags := cmd.Flags()
	if airGap, _ := flags.GetBool("air-gap"); !airGap {
		for _, name := range []string{"archive", "split", "bin", "arch", "key", "allow-unverified"} {
			if flags.Changed(name) {
				return werror.New("--"+name+" needs --air-gap", "Add --air-gap, or remove --"+name+".", nil)
			}
		}
		return nil
	}
	if flags.Changed("tag") {
		return werror.New("--tag does not work with --air-gap", "Remove --tag.", nil)
	}
	if archive, _ := flags.GetBool("archive"); flags.Changed("split") && !archive {
		return werror.New("--split needs --archive", "Add --archive, or remove --split.", nil)
	}
	return nil
}

// bundleAirGap writes the air-gapped bundle of the current context and prints its contents, size and digest.
// The first interrupt or termination signal stops the build, which removes its temporary files.
func bundleAirGap(cmd *cobra.Command) error {
	var options airgap.Options
	options.Output, _ = cmd.Flags().GetString("output")
	options.Binaries, _ = cmd.Flags().GetString("bin")
	options.Arch, _ = cmd.Flags().GetString("arch")
	options.Archive, _ = cmd.Flags().GetBool("archive")
	options.AllowUnverified, _ = cmd.Flags().GetBool("allow-unverified")
	if split, _ := cmd.Flags().GetString("split"); split != "" {
		size, err := airgap.ParseSize(split)
		if err != nil {
			return err
		}
		options.Split = size
	}
	proj, err := configureProject(cmd)
	if err != nil {
		return err
	}
	if cmd.Flags().Changed("key") {
		key, _ := cmd.Flags().GetString("key")
		options.Signer, err = airgap.LoadSigner(cmd.Context(), key, func() ([]byte, error) { return keyPassword(cmd) })
		if err != nil {
			return err
		}
	}
	builder := airgap.NewBuilder(proj.Runtime)
	if err := builder.Check(options); err != nil {
		return err
	}
	result, err := listArtifacts(proj, "", false)
	if err != nil {
		return err
	}
	architecture, err := builder.Architecture(options)
	if err != nil {
		return err
	}
	fmt.Printf("Cluster images: %s\n", architecture)
	defer presenter.GuardInterrupts()()
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	var summary *airgap.Summary
	err = presenter.Track(ctx, "bundle:air-gap", "Writing the bundle", func(ctx context.Context) error {
		summary, err = builder.Build(ctx, result, options)
		return err
	})
	if err != nil {
		return err
	}
	fmt.Print(summary)
	for _, warning := range summary.Warnings {
		fmt.Fprintln(os.Stderr, "warning: "+warning)
	}
	for _, note := range result.Notes {
		fmt.Fprintln(os.Stderr, note)
	}
	return nil
}

// init registers the bundle command and its flags with the root command.
func init() {
	rootCmd.AddCommand(bundleCmd)
	bundleCmd.Flags().StringP("output", "o", ".", "Output path for the archive. May be a file or a directory. With --air-gap, a new directory.")
	bundleCmd.Flags().StringP("tag", "t", "", "Tag in 'name:version' form. Required when metadata.yaml lacks name or version.")
	bundleCmd.Flags().Bool("air-gap", false, "Write everything that an air-gapped site needs for the current context.")
	bundleCmd.Flags().String("arch", "", "CPU architecture of the cluster images: amd64, arm64 or all. The default comes from the platform and the nodes of the context.")
	bundleCmd.Flags().Bool("archive", false, "Also write the air-gapped bundle to <output>.tar.")
	bundleCmd.Flags().String("split", "", "Cut the archive into parts of this size, such as 4GB or 700MB.")
	bundleCmd.Flags().String("bin", "", "Directory with the windsor binaries for the bundle, such as linux_amd64/windsor. A development build needs it.")
	bundleCmd.Flags().Bool("allow-unverified", false, "Write the air-gapped bundle when an image has no signature or a different signer. The bundle records each such image.")
	bundleCmd.Flags().String("key", "", "Sign the air-gapped bundle with this cosign private key file or KMS key, such as awskms:///alias/bundles.")
}
