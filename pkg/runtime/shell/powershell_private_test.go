package shell

import "testing"

// =============================================================================
// Test Private Methods
// =============================================================================

// TestQuotePowerShell covers quotePowerShell.
func TestQuotePowerShell(t *testing.T) {
	testCases := []struct {
		name     string
		value    string
		expected string
	}{
		{"Empty", "", "''"},
		{"SimpleValue", "simple", "'simple'"},
		{"Spaces", "value with spaces", "'value with spaces'"},
		{"JSONArray", `["item1","item2"]`, `'["item1","item2"]'`},
		{"JSONObject", `{"key": "value"}`, `'{"key": "value"}'`},
		{"DollarBacktickAndBackslash", "a$b`c\\d", "'a$b`c\\d'"},
		{"Newline", "a\nb", "'a\nb'"},
		{"Apostrophe", "a'b", "'a''b'"},
		{"LeftSingleQuotationMark", "a‘b", "('a'+[char]0x2018+'b')"},
		{"RightSingleQuotationMark", "a’b", "('a'+[char]0x2019+'b')"},
		{"LowSingleQuotationMark", "a‚b", "('a'+[char]0x201A+'b')"},
		{"ReversedSingleQuotationMark", "a‛b", "('a'+[char]0x201B+'b')"},
		{"AdjacentQuotes", "'‘’", "(''''+[char]0x2018+''+[char]0x2019+'')"},
		{"QuoteWithSpecialCharacters", "it’s $5", "('it'+[char]0x2019+'s $5')"},
		{"OtherLetter", "đ", "(''+[char]0x0111+'')"},
		{"SurrogatePair", "\U0001F600", "(''+[char]0xD83D+''+[char]0xDE00+'')"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Given a value
			// When quoting it for PowerShell
			got := quotePowerShell(tc.value)

			// Then the result is one ASCII expression with the same value
			if got != tc.expected {
				t.Errorf("Expected %q, got %q", tc.expected, got)
			}
		})
	}
}
