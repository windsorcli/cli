// The check command verifies that the required tools are installed.
// It provides the check node-health subcommand for the nodes of the cluster, and the check signers subcommand for
// the signer lists of the blueprints.

package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/runtime"
)

var (
	nodeHealthTimeout       time.Duration
	nodeHealthNodes         []string
	nodeHealthVersion       string
	k8sEndpoint             string
	checkNodeReady          bool
	nodeHealthSkipServices  []string
	nodeHealthWaitForReboot bool
)

// checkCmd verifies the local tools, their versions and the cloud credentials.
// It runs CheckAuth, which runs the cloud CLI. init and env do not run CheckAuth, because they must not use the cloud CLI.
var checkCmd = &cobra.Command{
	Use:   "check",
	Short: "Verify required tools are installed.",
	Long: `Runs the standard preflight in two passes: tool version checks for local CLIs (terraform, kubectl, talosctl, etc.), then a credential check for the platform configured on the current context (e.g. 'aws sts get-caller-identity' for platform aws).

Fails fast if a required tool is missing or at the wrong version, or if credentials don't resolve.`,
	Example: `# Verify the toolchain and cloud credentials
windsor check`,
	Annotations: map[string]string{
		"docs.seealso": "[`upgrade`](upgrade.md), [`up`](up.md)",
		"docs.source":  "cmd/check.go",
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		rt, err := checkRuntime(cmd)
		if err != nil {
			return err
		}

		if err := rt.CheckTools(); err != nil {
			return err
		}

		if err := rt.ToolsManager.CheckAuth(); err != nil {
			return err
		}

		return nil
	},
}

var checkNodeHealthCmd = &cobra.Command{
	Use:   "node-health",
	Short: "Check the health of cluster nodes.",
	Long: `Probe one or more cluster nodes for readiness. Useful after 'windsor upgrade' or for routine monitoring.

Windsor connects through the endpoints in TALOSCONFIG and sends each request to a --nodes address, as 'talosctl -e <endpoint> -n <node>' does. At least one of --nodes or --k8s-endpoint must be set.`,
	Example: `# Health-check one node, polling through a reboot
windsor check node-health --nodes=10.0.0.5 --wait-for-reboot

# Verify all nodes report Ready via the configured Kubernetes endpoint
windsor check node-health --k8s-endpoint --ready

# Check a specific Talos version on a set of nodes
windsor check node-health --nodes=10.0.0.5,10.0.0.6 --version=v1.13.3`,
	Annotations: map[string]string{
		"docs.seealso": "[`upgrade`](upgrade.md), [`up`](up.md)",
		"docs.source":  "cmd/check.go",
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {

		if len(nodeHealthNodes) == 0 && k8sEndpoint == "" {
			return werror.New("no health checks specified", "Set --nodes, --k8s-endpoint, or both.", nil)
		}

		if !cmd.Flags().Changed("timeout") {
			nodeHealthTimeout = constants.DefaultNodeHealthCheckTimeout
		}

		rt, err := checkRuntime(cmd)
		if err != nil {
			return err
		}

		comp := composer.NewComposer(rt)
		prov := provisioner.NewProvisioner(rt, comp.BlueprintHandler)

		outputFunc := func(output string) {
			fmt.Fprintln(cmd.OutOrStdout(), output)
		}

		k8sEndpointStr := k8sEndpoint
		if k8sEndpointStr == "" && checkNodeReady {
			k8sEndpointStr = "true"
		}

		options := provisioner.NodeHealthCheckOptions{
			Nodes:               nodeHealthNodes,
			Timeout:             nodeHealthTimeout,
			Version:             nodeHealthVersion,
			K8SEndpoint:         k8sEndpointStr,
			K8SEndpointProvided: k8sEndpoint != "" || checkNodeReady,
			CheckNodeReady:      checkNodeReady,
			SkipServices:        nodeHealthSkipServices,
			WaitForReboot:       nodeHealthWaitForReboot,
		}

		if err := prov.CheckNodeHealth(cmd.Context(), options, outputFunc); err != nil {
			return werror.Wrap(err, "error checking node health")
		}

		return nil
	},
}

// checkSignersCmd compares the signer lists with the inventory of whole sources, as show artifacts --all lists it.
var checkSignersCmd = &cobra.Command{
	Use:   "signers",
	Short: "Compare the signer lists with the images of the blueprint.",
	Long: `Read contexts/_template/signers.yaml, and the signer list in each oci:// source. Compare the lists with the images of 'windsor show artifacts --all'.

The command fails when no list has an image of the local blueprint, or when two lists expect different signers for an image. It also fails for a malformed or duplicate entry in a list, and for an unused entry in the local list.

The command verifies no signature. 'windsor bundle --air-gap' verifies the signature of each image.`,
	Example: `# Check the signer list of the blueprint
windsor check signers`,
	Annotations: map[string]string{
		"docs.seealso": "[Signers reference](../signers.md)\n" +
			"[`bundle`](bundle.md), [`show artifacts`](show-artifacts.md)",
		"docs.source": "cmd/check.go",
	},
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		proj, err := configureProject(cmd)
		if err != nil {
			return err
		}
		result, err := listArtifacts(proj, "", true)
		if err != nil {
			return err
		}
		images, covered, err := result.CheckSigners()
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "The signer lists have %d of the %d image repositories in the inventory.\n", covered, images)
		return nil
	},
}

// checkRuntime builds the runtime for a check command and loads the environment of the selected context.
// The cluster clients and cloud CLIs read KUBECONFIG, TALOSCONFIG and credentials from the process environment.
// It does not decrypt secrets.
func checkRuntime(cmd *cobra.Command) (*runtime.Runtime, error) {
	var rtOpts []*runtime.Runtime
	if overridesVal := cmd.Context().Value(runtimeOverridesKey); overridesVal != nil {
		rtOpts = []*runtime.Runtime{overridesVal.(*runtime.Runtime)}
	}

	rt := runtime.NewRuntime(rtOpts...)

	if err := rt.Shell.CheckTrustedDirectory(); err != nil {
		return nil, werror.New("not in a trusted directory", trustDirectoryHint, err)
	}

	if err := rt.ConfigHandler.LoadConfig(); err != nil {
		return nil, err
	}

	if !rt.ConfigHandler.IsLoaded() {
		return nil, werror.New("nothing to check", initProjectHint, nil)
	}

	if err := rt.LoadEnvironment(false); err != nil {
		return nil, werror.Wrap(err, "failed to load environment")
	}

	return rt, nil
}

// init registers the check command, its subcommands and its flags with the root command.
func init() {
	rootCmd.AddCommand(checkCmd)
	checkCmd.AddCommand(checkNodeHealthCmd)
	checkCmd.AddCommand(checkSignersCmd)

	checkNodeHealthCmd.Flags().DurationVar(&nodeHealthTimeout, "timeout", 0, "Maximum time to wait for each check to pass. Default 5m.")
	checkNodeHealthCmd.Flags().StringSliceVar(&nodeHealthNodes, "nodes", []string{}, "Talos node addresses to check. Windsor reaches them through the TALOSCONFIG endpoints.")
	checkNodeHealthCmd.Flags().StringVar(&nodeHealthVersion, "version", "", "Expected Talos version. Reports a mismatch if set.")
	checkNodeHealthCmd.Flags().StringVar(&k8sEndpoint, "k8s-endpoint", "", "Probe the Kubernetes API at this URL, or pass without value to use the configured endpoint.")
	checkNodeHealthCmd.Flags().Lookup("k8s-endpoint").NoOptDefVal = "true"
	checkNodeHealthCmd.Flags().BoolVar(&checkNodeReady, "ready", false, "Check Kubernetes node readiness in addition to Talos.")
	checkNodeHealthCmd.Flags().StringSliceVar(&nodeHealthSkipServices, "skip-services", []string{}, "Service names to ignore (e.g., dashboard).")
	checkNodeHealthCmd.Flags().BoolVar(&nodeHealthWaitForReboot, "wait-for-reboot", false, "Poll until the Talos API goes offline (reboot started), then wait for it to come back.")
}
