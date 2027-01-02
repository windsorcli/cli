// The PowerShell quoting turns values into ASCII-only PowerShell string expressions, because
// PowerShell decodes command output with the console code page. It has no build constraint, so its
// tests run on every platform.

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

// quotePowerShell returns value as a single-quoted PowerShell expression. Non-ASCII runes become
// [char] codes, since PowerShell also treats curly single quotes as quotes, and the result then gets
// parentheses so it stays one expression.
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
