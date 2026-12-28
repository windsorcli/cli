// The env command prints the shell commands that export the project environment variables.

package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// envErrorMarker is the prefix of the value that an env var gets when its expression fails.
const envErrorMarker = "<ERROR"

// hookLastErrorVar is the shell variable that holds the hash of the last notice that the hook printed.
const hookLastErrorVar = "WINDSOR_HOOK_LAST_ERROR"

// hookDetailsHint ends each notice that the hook prints.
const hookDetailsHint = "Run 'windsor env --verbose' for details."

var envCmd = &cobra.Command{
	Use:   "env",
	Short: "Print shell commands to export project env vars.",
	Long: `Print shell commands that export the project's environment variables.
Source the output of 'windsor env --export', or rely on 'windsor hook' to do this automatically when you
cd into a project.

The variables include AWS, Kubernetes, Docker, Talos, and Terraform credentials
and config paths derived from the current context.`,
	Example: `# Source env vars manually
eval "$(windsor env --export)"

# PowerShell
windsor env --export | Out-String | Invoke-Expression

# Same, with secrets decrypted (1Password / SOPS)
eval "$(windsor env --decrypt --export)"

# Export the variables to child processes (bash, zsh, fish; PowerShell on Windows)
eval "$(windsor env --export)"

# Show the NAME=value pairs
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
		export, _ := cmd.Flags().GetBool("export")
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
		hookErr := cmd.ErrOrStderr()
		if hook && rt.Global {
			printManagedRemovals(cmd, rt, shellName == "tcsh")
			return nil
		}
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
				printHookFailure(cmd, hookErr, rt, err, shellName == "tcsh")
				return nil
			}
			return err
		}

		if err := rt.ConfigHandler.LoadConfig(); err != nil {
			if hook {
				printHookFailure(cmd, hookErr, rt, err, shellName == "tcsh")
				return nil
			}
			return err
		}

		if err := rt.InitializeComponents(); err != nil {
			if hook {
				printHookFailure(cmd, hookErr, rt, err, shellName == "tcsh")
				return nil
			}
			return werror.Wrap(err, "failed to initialize components")
		}

		if err := composer.LoadBlueprintIfTerraformProject(rt, true); err != nil {
			if hook {
				printHookFailure(cmd, hookErr, rt, err, shellName == "tcsh")
				return nil
			}
			return werror.Wrap(err, "failed to load blueprint")
		}

		maskValues := verbose && !decrypt && !hook
		if err := rt.LoadEnvironment(decrypt || maskValues); err != nil {
			if hook {
				printHookFailure(cmd, hookErr, rt, err, shellName == "tcsh")
				return nil
			}
			return werror.Wrap(err, "failed to load environment")
		}
		if hook {
			printHookMarkers(cmd, hookErr, rt, rt.GetEnvVars(), shellName == "tcsh")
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
			if !hook {
				printSkippedNames(cmd.ErrOrStderr(), rt.GetEnvVars())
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
			if export {
				printSkippedNames(cmd.ErrOrStderr(), envVars)
			}
			if rt.Shell != nil && len(envVars) > 0 {
				outputFunc(rt.Shell.RenderEnvVars(envVars, export))
			}
		}

		return nil
	},
}

// init registers the env command and its flags with the root command.
func init() {
	envCmd.Flags().Bool("decrypt", false, "Decrypt secrets before exporting env vars.")
	envCmd.Flags().String("shell", "", "Print setenv commands for the given shell instead of POSIX export commands. Only tcsh is supported.")
	envCmd.Flags().Bool("export", false, "Print export commands for the current shell instead of NAME=value lines. Use it with eval, or on PowerShell with Invoke-Expression.")
	envCmd.Flags().Bool("hook", false, "Non-fatal mode: exit 0 on errors so a misconfigured project never breaks the prompt. On an error, print one line to stderr that names the error. Print the line again only when it changes. Print nothing in an untrusted directory or a global context. The shell hook installed by 'windsor hook' invokes 'windsor env --decrypt --hook' automatically.")
	rootCmd.AddCommand(envCmd)
}

// =============================================================================
// Helpers
// =============================================================================

// maskEnvVars returns a copy of envVars for 'windsor env --verbose' without '--decrypt'.
// Each registered secret in a value becomes "********", so a value that is a secret prints as "********".
// Text around a secret stays, and an error marker prints in full with any secret in it hidden.
// The scrub list is the set of values that the secret providers and the .env file registered with the shell.
func maskEnvVars(rt *runtime.Runtime, envVars map[string]string) map[string]string {
	masked := make(map[string]string, len(envVars))
	for name, value := range envVars {
		masked[name] = rt.Shell.ScrubSecrets(value)
	}
	return masked
}

// printHookFailure writes the one-line failure notice of the hook to stderr.
// It names the summary of err, on one line and with secrets scrubbed, and points to 'windsor env --verbose'.
// It prints the notice only when it differs from the last notice of this shell.
func printHookFailure(cmd *cobra.Command, hookErr io.Writer, rt *runtime.Runtime, err error, tcsh bool) {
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
	notice := fmt.Sprintf("windsor: environment not loaded: %s. %s\n", strings.TrimRight(summary, "."), hookDetailsHint)
	printHookNotice(cmd, hookErr, rt, notice, tcsh)
}

// skippedNamesNotice returns a sentence that names each env var that the shell commands skip, or "" for none.
// It escapes each name, so the sentence stays on one line.
func skippedNamesNotice(envVars map[string]string) string {
	skipped := shell.SkippedEnvNames(envVars)
	if len(skipped) == 0 {
		return ""
	}
	for i, name := range skipped {
		skipped[i] = strconv.QuoteToASCII(name)
	}
	return fmt.Sprintf("skipped env vars with invalid names: %s. Use only ASCII letters, digits, and underscores, and do not start with a digit.", strings.Join(skipped, ", "))
}

// printSkippedNames writes a warning to w when the shell commands skip an env var.
func printSkippedNames(w io.Writer, envVars map[string]string) {
	if notice := skippedNamesNotice(envVars); notice != "" {
		fmt.Fprintf(w, "Warning: %s\n", notice)
	}
}

// printHookMarkers writes a line to stderr that names each env var with an error marker as its value.
// It writes a second line that names each env var that the shell commands skip.
// It never prints a value. It prints the notice only when it differs from the last notice of this shell.
// When there is nothing to name, it clears the record of the last notice, so a later error prints again.
func printHookMarkers(cmd *cobra.Command, hookErr io.Writer, rt *runtime.Runtime, envVars map[string]string, tcsh bool) {
	var names []string
	for name, value := range envVars {
		if strings.HasPrefix(value, envErrorMarker) {
			names = append(names, name)
		}
	}
	var notice string
	if len(names) > 0 {
		sort.Strings(names)
		notice = fmt.Sprintf("windsor: environment loaded with errors in %s. %s\n", strings.Join(names, ", "), hookDetailsHint)
	}
	if skipped := skippedNamesNotice(envVars); skipped != "" {
		notice += "windsor: " + skipped + "\n"
	}
	printHookNotice(cmd, hookErr, rt, notice, tcsh)
}

// printHookNotice writes notice to hookErr when it differs from the last notice that the hook printed in this shell.
// The shell keeps a SHA-256 hash of the project root and the notice in WINDSOR_HOOK_LAST_ERROR.
// The variable never holds the notice, so it cannot hold a secret. A different project gives a different hash.
// An empty notice means the hook has no error. It then unsets the variable when the variable is set.
func printHookNotice(cmd *cobra.Command, hookErr io.Writer, rt *runtime.Runtime, notice string, tcsh bool) {
	last := rt.Shims.Getenv(hookLastErrorVar)
	if notice == "" {
		if last != "" {
			renderHookVar(cmd, rt, "", tcsh)
		}
		return
	}
	sum := sha256.Sum256([]byte(rt.ProjectRoot + "\n" + notice))
	hash := hex.EncodeToString(sum[:])
	if hash == last {
		return
	}
	fmt.Fprint(hookErr, notice)
	renderHookVar(cmd, rt, hash, tcsh)
}

// renderHookVar writes the command that sets WINDSOR_HOOK_LAST_ERROR to value in the shell.
// An empty value renders as an unset command.
func renderHookVar(cmd *cobra.Command, rt *runtime.Runtime, value string, tcsh bool) {
	vars := map[string]string{hookLastErrorVar: value}
	if tcsh {
		fmt.Fprint(cmd.OutOrStdout(), shell.RenderCsh(vars, nil))
		return
	}
	if rt.Shell != nil {
		fmt.Fprint(cmd.OutOrStdout(), rt.Shell.RenderEnvVars(vars, true))
	}
}

// printManagedRemovals prints unset commands for the env vars and aliases that the last hook run set, and for WINDSOR_HOOK_LAST_ERROR.
// The hook calls it outside a trusted project, so the shell does not keep the previous project's values.
func printManagedRemovals(cmd *cobra.Command, rt *runtime.Runtime, tcsh bool) {
	envVars, aliases := rt.ManagedRemovals()
	if rt.Shims.Getenv(hookLastErrorVar) != "" {
		envVars[hookLastErrorVar] = ""
	}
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
