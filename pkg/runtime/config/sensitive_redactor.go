// The SensitiveRedactor is a filter that hides sensitive values in command output.
// It provides redaction of strings, errors, and whole resources.
// It searches for the values, so it also finds a secret that an expression copied to another field.
// A nil redactor changes nothing.

package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// minEmbeddedLength is the length in bytes of the shortest value that the redactor finds in longer text.
const minEmbeddedLength = 4

// maxBase64Depth is the number of nested base64 layers that the redactor decodes.
const maxBase64Depth = 3

// lineBreak matches the space between two lines of a value, raw or as JSON escapes, with any indentation.
const lineBreak = `(?:\s|\\[nrt])+`

// base64Tokens match the runs of characters that can be standard or URL-safe base64.
var base64Tokens = []*regexp.Regexp{
	regexp.MustCompile(`[A-Za-z0-9+/]{4,}={0,2}`),
	regexp.MustCompile(`[A-Za-z0-9_-]{4,}={0,2}`),
}

// =============================================================================
// Types
// =============================================================================

// SensitiveRedactor replaces each known sensitive value with SensitiveRedactionMarker.
type SensitiveRedactor struct {
	exact     map[string]bool
	embedded  []string
	multiline []*regexp.Regexp
}

// textSpan is a half-open byte range of a string.
type textSpan struct {
	start int
	end   int
}

// =============================================================================
// Interfaces
// =============================================================================

// ExpressionResolver evaluates the ${...} expressions in a text against a scope.
type ExpressionResolver interface {
	Evaluate(text string, facetPath string, scope map[string]any, evaluateDeferred bool) (any, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewSensitiveRedactor creates a redactor for the values at sensitivePaths in each of the value maps.
// It ignores empty values, booleans, and values that contain an unresolved expression.
func NewSensitiveRedactor(sensitivePaths []string, valueMaps ...map[string]any) *SensitiveRedactor {
	r := &SensitiveRedactor{exact: make(map[string]bool)}
	for _, values := range valueMaps {
		for _, value := range SensitiveValues(values, sensitivePaths) {
			r.add(value)
		}
	}
	return r
}

// NewContextRedactor creates a redactor for the sensitive values of the current context.
// It reads the context values from the handler, and the same paths in the composed config scope.
// The resolver gives the result of each sensitive value that is an expression.
// The redactor ignores an expression that fails or that is deferred.
// Without a handler it returns nil. Without a resolver it ignores all expressions.
func NewContextRedactor(handler ConfigHandler, resolver ExpressionResolver, scope map[string]any) *SensitiveRedactor {
	if handler == nil {
		return nil
	}
	contextValues, err := handler.GetContextValues()
	if err != nil {
		contextValues = nil
	}
	paths := handler.GetSensitivePaths()
	r := NewSensitiveRedactor(paths, contextValues, scope)
	if resolver == nil {
		return r
	}
	for _, values := range []map[string]any{contextValues, scope} {
		for _, value := range SensitiveValues(values, paths) {
			r.addResolved(value, resolver, scope)
		}
	}
	return r
}

// =============================================================================
// Public Methods
// =============================================================================

// RedactString returns the marker when the text equals a sensitive value or its base64 form.
// In longer text, it replaces each sensitive value and each base64 token that contains one.
// It finds a value of more than one line with any indentation.
// It does not search longer text for a value under 4 bytes.
func (r *SensitiveRedactor) RedactString(text string) string {
	if r == nil || len(r.exact) == 0 {
		return text
	}
	if r.exact[strings.TrimSpace(text)] {
		return SensitiveRedactionMarker
	}
	spans := r.valueSpans(text)
	for _, token := range tokenSpans(text) {
		if r.tokenHoldsValue(text[token.start:token.end], maxBase64Depth) {
			spans = append(spans, token)
		}
	}
	return replaceSpans(text, spans)
}

// Redact returns a copy of the resource without its sensitive values, and does not change the original.
// The marker also replaces a number in an untyped field when the number equals a sensitive value.
// Map keys stay as they are.
func (r *SensitiveRedactor) Redact(resource any) any {
	if r == nil || len(r.exact) == 0 || resource == nil {
		return resource
	}
	return r.redactUntyped(resource)
}

// RedactError returns the error with its sensitive values replaced, in the message and in the remediation.
func (r *SensitiveRedactor) RedactError(err error) error {
	return werror.MapText(err, r.RedactString)
}

// =============================================================================
// Private Methods
// =============================================================================

// add records a value, its plain decimal form, its JSON-escaped forms, and its base64 forms.
func (r *SensitiveRedactor) add(value string) {
	value = strings.TrimSpace(value)
	if value == "" || value == "true" || value == "false" || containsExpression(value) {
		return
	}
	forms := append([]string{value}, escapedForms(value)...)
	if number, err := strconv.ParseFloat(value, 64); err == nil && strings.Contains(value, "e") {
		forms = append(forms, strconv.FormatFloat(number, 'f', -1, 64))
	}
	for _, form := range forms {
		if !r.exact[form] && len(form) >= minEmbeddedLength {
			r.embedded = append(r.embedded, form)
		}
		r.exact[form] = true
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		r.exact[encoding.EncodeToString([]byte(value))] = true
	}
	if strings.Contains(value, "\n") && len(value) >= minEmbeddedLength {
		r.multiline = append(r.multiline, linePattern(value))
	}
}

// addResolved records each scalar in the result of a value that contains an expression.
func (r *SensitiveRedactor) addResolved(value string, resolver ExpressionResolver, scope map[string]any) {
	if !containsExpression(value) {
		return
	}
	resolved, err := resolver.Evaluate(value, "", scope, false)
	if err != nil {
		return
	}
	var scalars []string
	collectScalars(resolved, &scalars)
	for _, scalar := range scalars {
		r.add(scalar)
	}
}

// valueSpans returns the range of each occurrence of each value in the text, overlaps included.
func (r *SensitiveRedactor) valueSpans(text string) []textSpan {
	var spans []textSpan
	for _, value := range r.embedded {
		for from := 0; ; {
			i := strings.Index(text[from:], value)
			if i < 0 {
				break
			}
			start := from + i
			spans = append(spans, textSpan{start, start + len(value)})
			from = start + 1
		}
	}
	for _, pattern := range r.multiline {
		for _, match := range pattern.FindAllStringIndex(text, -1) {
			spans = append(spans, textSpan{match[0], match[1]})
		}
	}
	return spans
}

// tokenHoldsValue reports whether the token decodes from base64 to text that contains a value.
// It tries each alignment, because a path or a word can stand directly before the encoded text.
func (r *SensitiveRedactor) tokenHoldsValue(token string, depth int) bool {
	token = strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(token, "="))
	for offset := 0; offset < 4 && offset < len(token); offset++ {
		encoded := token[offset:]
		if len(encoded)%4 == 1 {
			encoded = encoded[:len(encoded)-1]
		}
		decoded, err := base64.RawStdEncoding.DecodeString(encoded)
		if err == nil && r.holdsValue(string(decoded), depth-1) {
			return true
		}
	}
	return false
}

// holdsValue reports whether decoded text contains a value, directly or in a nested base64 token.
func (r *SensitiveRedactor) holdsValue(text string, depth int) bool {
	for _, value := range r.embedded {
		if strings.Contains(text, value) {
			return true
		}
	}
	for _, pattern := range r.multiline {
		if pattern.MatchString(text) {
			return true
		}
	}
	if depth == 0 {
		return false
	}
	for _, token := range tokenSpans(text) {
		if r.tokenHoldsValue(text[token.start:token.end], depth) {
			return true
		}
	}
	return false
}

// redactUntyped redacts a value whose field accepts any type, so the marker can replace a number.
func (r *SensitiveRedactor) redactUntyped(value any) any {
	switch v := value.(type) {
	case float32, float64:
		if r.exact[strconv.FormatFloat(reflect.ValueOf(v).Float(), 'f', -1, 64)] {
			return SensitiveRedactionMarker
		}
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		if r.exact[fmt.Sprint(v)] {
			return SensitiveRedactionMarker
		}
	}
	return r.redactValue(reflect.ValueOf(value)).Interface()
}

// redactValue returns a redacted copy of a value and keeps its type.
// A struct keeps its unexported fields and its typed numbers unchanged.
func (r *SensitiveRedactor) redactValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.String:
		return reflect.ValueOf(r.RedactString(v.String())).Convert(v.Type())
	case reflect.Interface, reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return v
		}
	}
	out := reflect.New(v.Type()).Elem()
	switch v.Kind() {
	case reflect.Interface:
		out.Set(reflect.ValueOf(r.redactUntyped(v.Interface())))
	case reflect.Pointer:
		out.Set(reflect.New(v.Type().Elem()))
		out.Elem().Set(r.redactValue(v.Elem()))
	case reflect.Map:
		out.Set(reflect.MakeMapWithSize(v.Type(), v.Len()))
		for _, key := range v.MapKeys() {
			out.SetMapIndex(key, r.redactValue(v.MapIndex(key)))
		}
	case reflect.Slice:
		out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
		for i := range v.Len() {
			out.Index(i).Set(r.redactValue(v.Index(i)))
		}
	case reflect.Struct:
		out.Set(v)
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				out.Field(i).Set(r.redactValue(v.Field(i)))
			}
		}
	default:
		return v
	}
	return out
}

// =============================================================================
// Helpers
// =============================================================================

// containsExpression reports whether the text contains an unresolved "${...}" expression.
func containsExpression(text string) bool {
	_, after, found := strings.Cut(text, "${")
	return found && strings.Contains(after, "}")
}

// escapedForms returns the text as JSON writes it in a string, with and without HTML escapes.
func escapedForms(text string) []string {
	var forms []string
	for _, escapeHTML := range []bool{false, true} {
		var buffer bytes.Buffer
		encoder := json.NewEncoder(&buffer)
		encoder.SetEscapeHTML(escapeHTML)
		if err := encoder.Encode(text); err != nil {
			continue
		}
		quoted := strings.TrimSpace(buffer.String())
		forms = append(forms, quoted[1:len(quoted)-1])
	}
	return forms
}

// linePattern returns a pattern for the lines of a value, each one raw or JSON-escaped.
// It ignores blank lines and the space around each line.
func linePattern(value string) *regexp.Regexp {
	var lines []string
	for line := range strings.Lines(value) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		forms := []string{regexp.QuoteMeta(line)}
		for _, form := range escapedForms(line) {
			forms = append(forms, regexp.QuoteMeta(form))
		}
		lines = append(lines, "(?:"+strings.Join(forms, "|")+")")
	}
	return regexp.MustCompile(strings.Join(lines, lineBreak))
}

// tokenSpans returns the range of each run of characters that can be base64.
func tokenSpans(text string) []textSpan {
	var spans []textSpan
	for _, pattern := range base64Tokens {
		for _, match := range pattern.FindAllStringIndex(text, -1) {
			spans = append(spans, textSpan{match[0], match[1]})
		}
	}
	return spans
}

// replaceSpans replaces each range with the marker. Ranges that overlap or touch give one marker.
func replaceSpans(text string, spans []textSpan) string {
	if len(spans) == 0 {
		return text
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out strings.Builder
	end := -1
	for _, span := range spans {
		if span.start > end {
			out.WriteString(text[max(end, 0):span.start])
			out.WriteString(SensitiveRedactionMarker)
		}
		end = max(end, span.end)
	}
	out.WriteString(text[end:])
	return out.String()
}
