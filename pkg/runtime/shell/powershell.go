// The PowerShell quoting turns values into PowerShell string expressions.
// It provides the quotes for the env var and alias commands in windows_shell.go.
// PowerShell decodes command output with the console code page, so the expressions are ASCII only.
// It has no build constraint, so its tests run on every platform.

package shell

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
)

// =============================================================================
// Helpers
// =============================================================================

// quotePowerShell returns value as a single-quoted PowerShell string literal.
// It doubles each ASCII single quote. It writes each other character that is not ASCII as a [char] code
// between literals, because PowerShell also reads U+2018, U+2019, U+201A, and U+201B as single quotes.
// Such a value gets parentheses, so that it is one expression in an assignment and in an argument.
func quotePowerShell(value string) string {
	var result strings.Builder
	joined := false
	for _, r := range value {
		switch {
		case r == '\'':
			result.WriteString("''")
		case r <= unicode.MaxASCII:
			result.WriteRune(r)
		default:
			joined = true
			for _, unit := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&result, "'+[char]0x%04X+'", unit)
			}
		}
	}
	if joined {
		return "('" + result.String() + "')"
	}
	return "'" + result.String() + "'"
}
