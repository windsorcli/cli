// The env command prints the shell commands that export the project environment variables.

package cmd

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// envErrorMarker is the prefix of the value that an env var gets when its expression fails.
const envErrorMarker = "<ERROR"

// envMask replaces a secret value in the output of 'windsor env --verbose'.
const envMask = "********"

// hookDetailsHint ends each notice that the hook prints.
const hookDetailsHint = "Run 'windsor env --verbose' for details."

var envCmd = &cobra.Command{
	Use:   "env",
	Short: "Print shell commands to export project env vars.",
	Long: `Print shell commands that export the project's environment variables.
Source the output, or rely on 'windsor hook' to do this automatically when you
cd into a project.

The variables include AWS, Kubernetes, Docker, Talos, and Terraform credentials
and config paths derived from the current context.`,
	Example: `# Source env vars manually
eval "$(windsor env)"

# Same, with secrets decrypted (1Password / SOPS)
eval "$(windsor env --decrypt)"

# Show what would be exported
windsor env

# tcsh
eval "` + "`" + `windsor env --shell tcsh` + "`" + `"`,
	Annotations: map[string]string{
		migrationNoticeAnnotation: "true",
		"docs.seealso":            "[`hook`](hook.md), [`exec`](exec.md)",
		"docs.source":             "cmd/env.go",
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		hook, _ := cmd.Flags().GetBool("hook")
		decrypt, _ := cmd.Flags().GetBool("decrypt")
		verbose, _ := cmd.Flags().GetBool("verbose")
		shellName, _ := cmd.Flags().GetString("shell")
		if shellName != "" && shellName != "tcsh" {
			return werror.New(fmt.Sprintf("Windsor cannot print env for the shell %q.", shellName),
				"Use --shell tcsh, or omit --shell for POSIX output.", nil)
		}

		if !hook && os.Getenv("NO_CACHE") == "" {
			if err := os.Setenv("NO_CACHE", "true"); err != nil {
				return werror.Wrap(err, "failed to set NO_CACHE environment variable")
			}
		}
		var rtOpts []*runtime.Runtime
		if overridesVal := cmd.Context().Value(runtimeOverridesKey); overridesVal != nil {
			rtOpts = []*runtime.Runtime{overridesVal.(*runtime.Runtime)}
		}

		rt := runtime.NewRuntime(rtOpts...)
		if hook && rt.Global {
			printManagedRemovals(cmd, rt, shellName == "tcsh")
			return nil
		}
		hookErr := cmd.ErrOrStderr()
		if hook {
			stderrNullFile, stderrNullErr := os.OpenFile(os.DevNull, os.O_WRONLY, 0600)
			if stderrNullErr == nil {
				originalStderr := os.Stderr
				os.Stderr = stderrNullFile
				defer func() {
					os.Stderr = originalStderr
					_ = stderrNullFile.Close()
				}()
			}
		}
		if err := rt.Shell.CheckTrustedDirectory(); err != nil {
			if hook {
				printManagedRemovals(cmd, rt, shellName == "tcsh")
				return nil
			}
			return werror.New("not in a trusted directory", trustDirectoryHint, err)
		}

		staleEnvs, staleAliases := rt.ManagedNames()
		if err := rt.HandleSessionReset(shellName == "tcsh"); err != nil {
			if hook {
				printHookFailure(hookErr, rt, err)
				return nil
			}
			return err
		}

		if err := rt.ConfigHandler.LoadConfig(); err != nil {
			if hook {
				printHookFailure(hookErr, rt, err)
				return nil
			}
			return err
		}

		if err := rt.InitializeComponents(); err != nil {
			if hook {
				printHookFailure(hookErr, rt, err)
				return nil
			}
			return werror.Wrap(err, "failed to initialize components")
		}

		if err := composer.LoadBlueprintIfTerraformProject(rt, true); err != nil {
			if hook {
				printHookFailure(hookErr, rt, err)
				return nil
			}
			return werror.Wrap(err, "failed to load blueprint")
		}

		maskValues := verbose && !decrypt && !hook
		if err := rt.LoadEnvironment(decrypt || maskValues); err != nil {
			if hook {
				printHookFailure(hookErr, rt, err)
				return nil
			}
			return werror.Wrap(err, "failed to load environment")
		}
		if hook {
			printHookMarkers(hookErr, rt.GetEnvVars())
		}

		outputFunc := func(output string) {
			if output != "" {
				fmt.Fprint(cmd.OutOrStdout(), output)
			}
		}

		if shellName == "tcsh" {
			var aliases map[string]string
			if hook {
				aliases = rt.GetAliases()
			}
			outputFunc(shell.RenderCsh(shell.WithRemoved(rt.GetEnvVars(), staleEnvs), shell.WithRemoved(aliases, staleAliases)))
		} else if hook {
			if rt.Shell != nil && len(rt.GetEnvVars()) > 0 {
				outputFunc(rt.Shell.RenderEnvVars(rt.GetEnvVars(), true))
			}
			if rt.Shell != nil && len(rt.GetAliases()) > 0 {
				outputFunc(rt.Shell.RenderAliases(rt.GetAliases()))
			}
		} else {
			envVars := rt.GetEnvVars()
			if maskValues {
				envVars = maskEnvVars(rt, envVars)
			}
			if rt.Shell != nil && len(envVars) > 0 {
				outputFunc(rt.Shell.RenderEnvVars(envVars, false))
			}
		}

		return nil
	},
}

// init registers the env command and its flags with the root command.
func init() {
	envCmd.Flags().Bool("decrypt", false, "Decrypt secrets before exporting env vars.")
	envCmd.Flags().String("shell", "", "Print setenv commands for the given shell instead of POSIX export commands. Only tcsh is supported.")
	envCmd.Flags().Bool("hook", false, "Non-fatal mode: exit 0 on errors so a misconfigured project never breaks the prompt. On an error, print one line to stderr that names the error. Print nothing in an untrusted directory or a global context. The shell hook installed by 'windsor hook' invokes 'windsor env --decrypt --hook' automatically.")
	rootCmd.AddCommand(envCmd)
}

// =============================================================================
// Helpers
// =============================================================================

// maskEnvVars returns a copy of envVars for 'windsor env --verbose' without '--decrypt'.
// A value that holds a resolved secret becomes "********". An error marker prints in full, with any secret in it hidden.
// The scrub list is the set of values that the secret providers and the .env file registered with the shell.
func maskEnvVars(rt *runtime.Runtime, envVars map[string]string) map[string]string {
	masked := make(map[string]string, len(envVars))
	for name, value := range envVars {
		scrubbed := rt.Shell.ScrubSecrets(value)
		if scrubbed != value && !strings.HasPrefix(value, envErrorMarker) {
			scrubbed = envMask
		}
		masked[name] = scrubbed
	}
	return masked
}

// printHookFailure writes the one-line failure notice of the hook to w.
// It names the summary of err, on one line and with secrets scrubbed, and points to 'windsor env --verbose'.
func printHookFailure(w io.Writer, rt *runtime.Runtime, err error) {
	summary := err.Error()
	if we := werror.Find(err); we != nil && we.Message != "" {
		summary = we.Message
	}
	if line, _, _ := strings.Cut(strings.TrimSpace(summary), "\n"); line != "" {
		summary = line
	}
	if rt.Shell != nil {
		summary = rt.Shell.ScrubSecrets(summary)
	}
	fmt.Fprintf(w, "windsor: environment not loaded: %s. %s\n", strings.TrimRight(summary, "."), hookDetailsHint)
}

// printHookMarkers writes a one-line notice to w that names each env var with an error marker as its value.
// It prints nothing when no value holds a marker. It never prints a value.
func printHookMarkers(w io.Writer, envVars map[string]string) {
	var names []string
	for name, value := range envVars {
		if strings.HasPrefix(value, envErrorMarker) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)
	fmt.Fprintf(w, "windsor: environment loaded with errors in %s. %s\n", strings.Join(names, ", "), hookDetailsHint)
}

// printManagedRemovals prints unset commands for the env vars and aliases that the last hook run set.
// The hook calls it outside a trusted project, so the shell does not keep the previous project's values.
func printManagedRemovals(cmd *cobra.Command, rt *runtime.Runtime, tcsh bool) {
	envVars, aliases := rt.ManagedRemovals()
	if len(envVars) == 0 && len(aliases) == 0 {
		return
	}
	if tcsh {
		fmt.Fprint(cmd.OutOrStdout(), shell.RenderCsh(envVars, aliases))
		return
	}
	if rt.Shell == nil {
		return
	}
	fmt.Fprint(cmd.OutOrStdout(), rt.Shell.RenderEnvVars(envVars, true))
	if len(aliases) > 0 {
		fmt.Fprint(cmd.OutOrStdout(), rt.Shell.RenderAliases(aliases))
	}
}
