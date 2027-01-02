// The Resolver behind secret(). It asks the configured providers in order, and registers every value it gets
// with the shell so output scrubbing hides it. Dotted notations such as op.vault.item.field are rewritten to
// secret() calls.

package secrets

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Constants
// =============================================================================

// secretArgsRemediation is the hint for a secret() call with the wrong number or type of arguments.
const secretArgsRemediation = `Call secret() with string arguments in the order vault, item, field. The field is optional.`

// =============================================================================
// Vars
// =============================================================================

var version = "dev"

var legacyBracePattern = regexp.MustCompile(`\${{\s*(.*?)\s*}}`)

// exactSecretCallPattern matches a lone secret() call with 2 or 3 double-quoted arguments. An argument can't
// contain a double quote, even an escaped one.
var exactSecretCallPattern = regexp.MustCompile(`^secret\(\s*"[^"]*"\s*,\s*"[^"]*"\s*(,\s*"[^"]*"\s*)?\)$`)

// =============================================================================
// Types
// =============================================================================

// SecretRef is a secret reference after every notation has been normalized.
type SecretRef struct {
	Vault string // "sops" or a 1Password vault ID
	Item  string // item name or SOPS key path
	Field string // field name (empty for SOPS)
}

// OnePasswordVault is a configured 1Password vault. ID is the alias used in secret(), Name is the vault
// name, and URL is the account.
type OnePasswordVault struct {
	ID   string
	Name string
	URL  string
}

// DeferredError means a secret expression should be kept for a later pass. It is control flow, not a
// failure.
type DeferredError struct {
	Expression string
	Message    string
}

// Error returns Message, or a default that quotes the expression.
func (e *DeferredError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("deferred expression: %s", e.Expression)
}

// =============================================================================
// Interfaces
// =============================================================================

// Provider is a secrets backend.
type Provider interface {
	// LoadSecrets unlocks the provider. Some backends read their files here.
	LoadSecrets() error

	// Resolve returns the value for ref. handled is false when the vault belongs to another provider.
	Resolve(ref SecretRef) (string, bool, error)
}

// Checker is implemented by providers that can test access before any secret is read. Account names the
// backend in messages, and providers sharing an account are checked once.
type Checker interface {
	Account() string
	Check() error
}

// =============================================================================
// Resolver
// =============================================================================

// Resolver routes secret references to providers and implements the secret() helper.
type Resolver struct {
	providers []Provider
	shell     shell.Shell
}

// NewResolver returns a Resolver. Providers are tried in order. A nil shell skips scrubbing registration.
func NewResolver(providers []Provider, sh shell.Shell) *Resolver {
	return &Resolver{
		providers: providers,
		shell:     sh,
	}
}

// Resolve returns the value from the first provider that handles ref, and registers it for scrubbing. It
// fails if no provider handles the vault.
func (r *Resolver) Resolve(ref SecretRef) (string, error) {
	for _, p := range r.providers {
		value, handled, err := p.Resolve(ref)
		if !handled {
			continue
		}
		if err != nil {
			return "", err
		}
		if r.shell != nil {
			r.shell.RegisterResolvedSecret(value)
		}
		return value, nil
	}
	return "", werror.New(fmt.Sprintf("No secrets provider handles the vault %q.", ref.Vault),
		`Set secrets.sops.enabled to true to use the "sops" vault, or add the vault under secrets.onepassword.vaults.`, nil)
}

// EvaluateHelper implements secret(vault, item[, field]). It returns a DeferredError until deferred is true,
// so secrets are only read on the late pass.
func (r *Resolver) EvaluateHelper(params []any, deferred bool) (any, error) {
	vault, item, field, err := parseHelperParams(params)
	if err != nil {
		return nil, err
	}
	if !deferred {
		return nil, &DeferredError{
			Expression: fmt.Sprintf(`secret("%s", "%s", "%s")`, vault, item, field),
			Message:    "secret expression is deferred",
		}
	}
	ref := SecretRef{Vault: vault, Item: item, Field: field}
	return r.Resolve(ref)
}

// LoadAll unlocks every provider and stops at the first error.
func (r *Resolver) LoadAll() error {
	for _, p := range r.providers {
		if err := p.LoadSecrets(); err != nil {
			return err
		}
	}
	return nil
}

// CheckReachable checks each 1Password account once, with a progress step for each. It keeps going on
// failure and returns all errors joined, so one run shows every unreachable account.
func (r *Resolver) CheckReachable(ctx context.Context) error {
	seen := make(map[string]bool)
	var errs []error
	for _, p := range r.providers {
		c, ok := p.(Checker)
		if !ok || seen[c.Account()] {
			continue
		}
		seen[c.Account()] = true
		err := presenter.Track(ctx, "secrets", fmt.Sprintf("Checking 1Password access (%s)", c.Account()), func(context.Context) error {
			return c.Check()
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// =============================================================================
// Notation Functions
// =============================================================================

const (
	secretPrefix       = "secret."
	secretsPrefix      = "secrets."
	secretHelperPrefix = "secret("
)

// NormalizeExpression rewrites secret.op.vault.item.field, sops.key.path and the like to a secret() call.
// "secrets." works like "secret.". A secret() call comes back trimmed with false, and anything else as ""
// with false.
func NormalizeExpression(expr string) (string, bool) {
	trimmed := strings.TrimSpace(expr)

	if strings.HasPrefix(trimmed, secretHelperPrefix) {
		return trimmed, false
	}

	if parts, ok := parseSecretNotationParts(trimmed); ok {
		if rewritten, ok := rewriteNotationParts(parts); ok {
			return rewritten, true
		}
	}

	if strings.HasPrefix(trimmed, "op.") || strings.HasPrefix(trimmed, "op[") {
		parts := parseKeys(trimmed)
		if len(parts) >= 1 && strings.EqualFold(parts[0], "op") {
			if rewritten, ok := rewriteNotationParts(parts); ok {
				return rewritten, true
			}
		}
	}
	if strings.HasPrefix(trimmed, "sops.") || strings.HasPrefix(trimmed, "sops[") {
		parts := parseKeys(trimmed)
		if len(parts) >= 1 && strings.EqualFold(parts[0], "sops") {
			if rewritten, ok := rewriteNotationParts(parts); ok {
				return rewritten, true
			}
		}
	}

	return "", false
}

// NormalizeLegacyBraces rewrites ${{ expr }} to ${ expr }.
func NormalizeLegacyBraces(value string) string {
	return legacyBracePattern.ReplaceAllString(value, `${ $1 }`)
}

// isSecretExpression reports whether expr starts with secret., secrets. or secret(. The bare op. and sops.
// forms don't count.
func isSecretExpression(expr string) bool {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return false
	}
	return strings.HasPrefix(trimmed, secretPrefix) ||
		strings.HasPrefix(trimmed, secretsPrefix) ||
		strings.HasPrefix(trimmed, secretHelperPrefix)
}

// IsCacheable reports whether expr is a lone secret reference, so its TF_VAR value can be reused from cache.
func IsCacheable(expr string) bool {
	trimmed := strings.TrimSpace(expr)
	if isExactSecretHelperCall(trimmed) {
		return true
	}
	_, rewritten := NormalizeExpression(trimmed)
	return rewritten
}

// =============================================================================
// Private Helpers
// =============================================================================

// missingOnePasswordFieldError is returned for a 1Password secret() call without a field.
func missingOnePasswordFieldError(ref SecretRef) error {
	return werror.New(fmt.Sprintf("The secret(%q, %q) call names no field, which a 1Password vault needs.", ref.Vault, ref.Item),
		"Add the field name as the third argument of secret().", nil)
}

// parseHelperParams checks for 2 or 3 string arguments and returns vault, item and field. A missing field is
// "".
func parseHelperParams(params []any) (string, string, string, error) {
	if len(params) != 2 && len(params) != 3 {
		return "", "", "", werror.New(fmt.Sprintf("The secret() helper takes 2 or 3 arguments, but the call has %d.", len(params)), secretArgsRemediation, nil)
	}
	vault, ok := params[0].(string)
	if !ok {
		return "", "", "", werror.New(fmt.Sprintf("The secret() vault argument must be a string, not %T.", params[0]), secretArgsRemediation, nil)
	}
	item, ok := params[1].(string)
	if !ok {
		return "", "", "", werror.New(fmt.Sprintf("The secret() item argument must be a string, not %T.", params[1]), secretArgsRemediation, nil)
	}
	field := ""
	if len(params) == 3 {
		field, ok = params[2].(string)
		if !ok {
			return "", "", "", werror.New(fmt.Sprintf("The secret() field argument must be a string, not %T.", params[2]), secretArgsRemediation, nil)
		}
	}
	return vault, item, field, nil
}

// isExactSecretHelperCall reports whether expr is a lone secret() call with no surrounding operators.
func isExactSecretHelperCall(expr string) bool {
	return exactSecretCallPattern.MatchString(expr)
}

// parseSecretNotationParts splits what follows secret. or secrets. into parts. It reports false if there are
// none or one is blank.
func parseSecretNotationParts(expression string) ([]string, bool) {
	rawPath, ok := stripSecretPrefix(expression)
	if !ok {
		return nil, false
	}
	parts := parseKeys(rawPath)
	if len(parts) == 0 {
		return nil, false
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			return nil, false
		}
	}
	return parts, true
}

// rewriteNotationParts builds the secret() call. op needs exactly vault, item and field. sops joins the rest
// into a single dotted key.
func rewriteNotationParts(parts []string) (string, bool) {
	if len(parts) == 0 {
		return "", false
	}
	switch strings.ToLower(parts[0]) {
	case "op":
		if len(parts) != 4 {
			return "", false
		}
		return fmt.Sprintf("secret(%q, %q, %q)", parts[1], parts[2], parts[3]), true
	case "sops":
		if len(parts) < 2 {
			return "", false
		}
		return fmt.Sprintf("secret(%q, %q, %q)", "sops", strings.Join(parts[1:], "."), ""), true
	default:
		return "", false
	}
}

// stripSecretPrefix removes a leading secret. or secrets. and reports false if there's none or nothing
// follows.
func stripSecretPrefix(expression string) (string, bool) {
	rawPath := expression
	switch {
	case strings.HasPrefix(rawPath, secretPrefix):
		rawPath = strings.TrimPrefix(rawPath, secretPrefix)
	case strings.HasPrefix(rawPath, secretsPrefix):
		rawPath = strings.TrimPrefix(rawPath, secretsPrefix)
	default:
		return "", false
	}
	if strings.TrimSpace(rawPath) == "" {
		return "", false
	}
	return rawPath, true
}

// parseKeys splits a dot and bracket path into keys. Quotes are dropped, backslash escapes work only inside
// quoted brackets, and it reads byte by byte, so non-ASCII keys come out garbled.
func parseKeys(path string) []string {
	var keys []string
	var currentKey strings.Builder
	var bracketDepth int
	inQuotes := false
	justClosedBracket := false

	trimmedPath := strings.TrimSpace(path)

	for i := 0; i < len(trimmedPath); i++ {
		char := rune(trimmedPath[i])
		switch char {
		case '[':
			if !inQuotes {
				if bracketDepth == 0 {
					if currentKey.Len() > 0 {
						keys = append(keys, currentKey.String())
						currentKey.Reset()
					}
					justClosedBracket = false
				} else {
					currentKey.WriteRune(char)
				}
				bracketDepth++
			} else {
				currentKey.WriteRune(char)
			}
		case ']':
			if !inQuotes {
				bracketDepth--
				if bracketDepth < 0 {
					bracketDepth = 0
				}
				if bracketDepth == 0 {
					if currentKey.Len() > 0 {
						keys = append(keys, currentKey.String())
						currentKey.Reset()
					} else {
						keys = append(keys, "")
					}
					justClosedBracket = true
				} else {
					currentKey.WriteRune(char)
				}
			} else {
				currentKey.WriteRune(char)
			}
		case '.':
			if bracketDepth == 0 && !inQuotes {
				if currentKey.Len() > 0 {
					keys = append(keys, currentKey.String())
					currentKey.Reset()
					justClosedBracket = false
				} else {
					if !justClosedBracket {
						keys = append(keys, "")
					}
					justClosedBracket = false
				}
			} else {
				currentKey.WriteRune(char)
			}
		case '"', '\'':
			if bracketDepth > 0 {
				inQuotes = !inQuotes
			}
			justClosedBracket = false
		case '\\':
			if bracketDepth > 0 && inQuotes && i+1 < len(trimmedPath) {
				i++
				currentKey.WriteRune(rune(trimmedPath[i]))
			} else {
				currentKey.WriteRune(char)
			}
			justClosedBracket = false
		default:
			currentKey.WriteRune(char)
			justClosedBracket = false
		}
	}

	if currentKey.Len() > 0 || !justClosedBracket {
		keys = append(keys, currentKey.String())
	}

	return keys
}
