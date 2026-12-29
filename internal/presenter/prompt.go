// The prompt check decides whether a command can ask the user a question.
// It provides CanPrompt, and IsCI for the environment part of the decision.
// A command that cannot ask must finish or stop without an answer.
// A CI job with a terminal gets no question, because nobody can answer it.

package presenter

import (
	"os"

	"golang.org/x/term"
)

// =============================================================================
// Public Methods
// =============================================================================

// CanPrompt reports whether stdin and stderr are terminals and the command does not run in CI.
func CanPrompt() bool {
	return !IsCI(os.LookupEnv) && isTerminal(os.Stdin) && isTerminal(os.Stderr)
}

// IsCI reports whether the environment is that of a CI job. CI must have a value other than
// "false" or "0", or TF_BUILD must be set.
func IsCI(lookupEnv func(string) (string, bool)) bool {
	if _, ok := lookupEnv("TF_BUILD"); ok {
		return true
	}
	value, _ := lookupEnv("CI")
	return value != "" && value != "false" && value != "0"
}

// =============================================================================
// Helpers
// =============================================================================

// isTerminal reports whether the file is a terminal.
func isTerminal(file *os.File) bool {
	return term.IsTerminal(int(file.Fd())) // #nosec G115 -- file descriptors are small, safe to cast to int
}
