// Turns a kaptinlin evaluation result into one line per violation. Duplicates are dropped, required
// errors merged and restatements hidden. A closing note counts the hidden errors that --debug shows.

package config

import (
	"fmt"
	"sort"
	"strings"

	"github.com/kaptinlin/jsonschema"
	"github.com/windsorcli/cli/pkg/debug"
)

// =============================================================================
// Constants
// =============================================================================

// structuralValidationKeywords only say that something nested failed, not why, so they're hidden
// when a more specific violation is present.
var structuralValidationKeywords = map[string]bool{
	"properties": true,
	"allOf":      true,
	"anyOf":      true,
	"oneOf":      true,
	"if":         true,
	"then":       true,
}

// =============================================================================
// Types
// =============================================================================

// validationError is one formatted error line and the parts it was built from.
type validationError struct {
	location string
	keyword  string
	message  string
	line     string
}

// =============================================================================
// Helpers
// =============================================================================

// collectErrors returns the error lines for a failed result, or nil for a valid one. Branches of
// allOf or if often report the same line, which is listed once.
func collectErrors(result *jsonschema.EvaluationResult, redactor *SensitiveRedactor) []string {
	if result.IsValid() {
		return nil
	}
	list := result.ToList(true)
	redactList(list, redactor)
	return flattenErrorList(list)
}

// redactList redacts each message in the list and its nested lists, in place.
func redactList(list *jsonschema.List, redactor *SensitiveRedactor) {
	for keyword, message := range list.Errors {
		list.Errors[keyword] = redactor.RedactString(message)
	}
	for i := range list.Details {
		redactList(&list.Details[i], redactor)
	}
}

// flattenErrorList dedupes and filters the walked errors. It always returns at least one line,
// "validation failed" if the list carries none.
func flattenErrorList(list *jsonschema.List) []string {
	var raw []validationError
	walkList(list, "", &raw)
	if len(raw) == 0 {
		return []string{"validation failed"}
	}

	seen := make(map[string]bool, len(raw))
	deduped := make([]validationError, 0, len(raw))
	for _, e := range raw {
		if seen[e.line] {
			continue
		}
		seen[e.line] = true
		deduped = append(deduped, e)
	}

	deduped, hidden := focusOnSpecificViolations(deduped)
	deduped = mergeRequiredDuplicates(deduped)
	deduped, dropped := dropRedundantRequiredCompanions(deduped)
	hidden += dropped
	deduped = hideStructuralRestatements(deduped)

	errs := make([]string, 0, len(deduped)+1)
	for _, e := range deduped {
		errs = append(errs, e.line)
	}
	if hidden > 0 {
		errs = append(errs, fmt.Sprintf("%d other error(s) are hidden. Run with --debug to see them. Fix the error(s) above and run the command again.", hidden))
	}
	return errs
}

// walkList emits an error per location and keyword, joining each child's local location onto its
// parent's to get a full JSON Pointer. Valid subtrees and "if" conditions are skipped.
func walkList(list *jsonschema.List, parent string, errs *[]validationError) {
	if list.Valid || list.EvaluationPath == "/if" {
		return
	}
	loc := joinInstanceLocation(parent, list.InstanceLocation)
	display := loc
	if display == "" {
		display = "/"
	}
	for keyword, msg := range list.Errors {
		*errs = append(*errs, validationError{
			location: display,
			keyword:  keyword,
			message:  msg,
			line:     fmt.Sprintf("%s: %s: %s", display, keyword, msg),
		})
	}
	for i := range list.Details {
		walkList(&list.Details[i], loc, errs)
	}
}

// quotedToken returns the first single-quoted token in a message, or "" if there isn't one.
func quotedToken(message string) string {
	tokens := quotedTokens(message)
	if len(tokens) == 0 {
		return ""
	}
	return tokens[0]
}

// quotedTokens returns every single-quoted token in a message, in order, or nil.
func quotedTokens(message string) []string {
	var tokens []string
	rest := message
	for {
		start := strings.IndexByte(rest, '\'')
		if start < 0 {
			return tokens
		}
		rest = rest[start+1:]
		end := strings.IndexByte(rest, '\'')
		if end < 0 {
			return tokens
		}
		tokens = append(tokens, rest[:end])
		rest = rest[end+1:]
	}
}

// cascadePairedNames finds top-level names that are both missing at the root and "null, should be
// object" at their own path. Composition fills those objects in later, so the pair is usually
// noise.
func cascadePairedNames(errs []validationError) map[string]bool {
	nullAt := map[string]bool{}
	for _, e := range errs {
		if e.keyword == "type" && strings.Contains(e.message, "null") && strings.Contains(e.message, "object") {
			nullAt[strings.TrimPrefix(e.location, "/")] = true
		}
	}
	paired := map[string]bool{}
	for _, e := range errs {
		if e.location != "/" || e.keyword != "required" {
			continue
		}
		if name := quotedToken(e.message); name != "" && nullAt[name] {
			paired[name] = true
		}
	}
	return paired
}

// isCascadeProne reports whether e is the root required error or a type error for a paired name. A
// required error is judged by its first name only.
func isCascadeProne(e validationError, paired map[string]bool) bool {
	switch e.keyword {
	case "required":
		return e.location == "/" && paired[quotedToken(e.message)]
	case "type":
		return paired[strings.TrimPrefix(e.location, "/")]
	}
	return false
}

// focusOnSpecificViolations hides cascade-prone errors, but only if a specific violation remains
// to show. It returns what is left and the hidden count, and debug-logs the hidden lines.
func focusOnSpecificViolations(errs []validationError) ([]validationError, int) {
	paired := cascadePairedNames(errs)
	var visible, cascade []validationError
	specificCount := 0
	for _, e := range errs {
		if isCascadeProne(e, paired) {
			cascade = append(cascade, e)
			continue
		}
		if !structuralValidationKeywords[e.keyword] {
			specificCount++
		}
		visible = append(visible, e)
	}
	if specificCount == 0 || len(cascade) == 0 {
		return errs, 0
	}

	for _, e := range cascade {
		debug.Log("hidden validation error: %s", e.line)
	}
	return visible, len(cascade)
}

// hideStructuralRestatements drops structural errors if anything more specific exists. They're
// debug-logged but not counted as hidden.
func hideStructuralRestatements(errs []validationError) []validationError {
	var specific, structural []validationError
	for _, e := range errs {
		if structuralValidationKeywords[e.keyword] {
			structural = append(structural, e)
		} else {
			specific = append(specific, e)
		}
	}
	if len(specific) == 0 || len(structural) == 0 {
		return errs
	}
	for _, e := range structural {
		debug.Log("hidden validation error: %s", e.line)
	}
	return specific
}

// mergeRequiredDuplicates folds the "required" errors at each location into one, at the first
// one's position, with the names sorted.
func mergeRequiredDuplicates(errs []validationError) []validationError {
	type group struct {
		idx   int
		names []string
		seen  map[string]bool
	}
	groups := make(map[string]*group)
	merged := make([]validationError, 0, len(errs))
	for _, e := range errs {
		if e.keyword != "required" {
			merged = append(merged, e)
			continue
		}
		g, ok := groups[e.location]
		if !ok {
			g = &group{idx: len(merged), seen: map[string]bool{}}
			groups[e.location] = g
			merged = append(merged, e)
		}
		for _, name := range quotedTokens(e.message) {
			if !g.seen[name] {
				g.seen[name] = true
				g.names = append(g.names, name)
			}
		}
	}
	for loc, g := range groups {
		sort.Strings(g.names)
		message := formatRequiredMessage(g.names)
		merged[g.idx] = validationError{
			location: loc,
			keyword:  "required",
			message:  message,
			line:     fmt.Sprintf("%s: required: %s", loc, message),
		}
	}
	return merged
}

// formatRequiredMessage words a list of missing names the way kaptinlin does.
func formatRequiredMessage(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "'" + n + "'"
	}
	if len(quoted) == 1 {
		return fmt.Sprintf("Required property %s is missing", quoted[0])
	}
	return fmt.Sprintf("Required properties %s are missing", strings.Join(quoted, ", "))
}

// dropRedundantRequiredCompanions removes const and null type errors on fields a required error
// already names, even if that's all there is. It returns the rest and the dropped count.
func dropRedundantRequiredCompanions(errs []validationError) ([]validationError, int) {
	requiredNames := make(map[string]map[string]bool)
	for _, e := range errs {
		if e.keyword != "required" {
			continue
		}
		set := requiredNames[e.location]
		if set == nil {
			set = map[string]bool{}
			requiredNames[e.location] = set
		}
		for _, name := range quotedTokens(e.message) {
			set[name] = true
		}
	}

	out := make([]validationError, 0, len(errs))
	dropped := 0
	for _, e := range errs {
		isCompanion := e.keyword == "const" || (e.keyword == "type" && strings.Contains(e.message, "null"))
		if isCompanion {
			parent, name := splitInstanceLocation(e.location)
			if requiredNames[parent][name] {
				debug.Log("hidden validation error: %s", e.line)
				dropped++
				continue
			}
		}
		out = append(out, e)
	}
	if dropped == 0 {
		return errs, 0
	}
	return out, dropped
}

// splitInstanceLocation splits "/cluster/driver" into "/cluster" and "driver". A top-level name
// gets "/" as its parent.
func splitInstanceLocation(loc string) (parent, name string) {
	trimmed := strings.TrimPrefix(loc, "/")
	idx := strings.LastIndexByte(trimmed, '/')
	if idx < 0 {
		return "/", trimmed
	}
	return "/" + trimmed[:idx], trimmed[idx+1:]
}

// joinInstanceLocation appends child to parent, where "" and "/" mean the root. A child that
// already starts with the parent isn't prefixed again.
func joinInstanceLocation(parent, child string) string {
	switch {
	case child == "" || child == "/":
		return parent
	case parent == "" || parent == "/":
		return child
	case strings.HasPrefix(child, parent+"/"):
		return child
	default:
		return parent + child
	}
}
