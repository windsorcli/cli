// The digester makes the salted digests of a plan record.
// It provides the redaction that keeps sensitive values out of each digest.
// Terraform marks a value as sensitive in its plan document, and the scrub function finds the values of the cli.
// A redacted value adds only the name of its attribute to the digest.

package planrecord

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

const (
	saltSize           = 32
	scrubbedMarker     = "********"
	maxEncodedDepth    = 4
	minBase64Length    = 8
	redactedValueLabel = "(sensitive)"
)

// =============================================================================
// Types
// =============================================================================

// digester makes digests with one salt. scrub replaces each registered secret in a text.
type digester struct {
	salt  []byte
	scrub func(string) string
}

// masks holds the sensitive marks for one value.
// exact is the mark of the value. loose is the mark of the prior value, which can have another element order.
type masks struct {
	exact any
	loose []any
}

// redaction collects the names of the attributes that one digest leaves out.
type redaction struct {
	digester *digester
	names    []string
}

// =============================================================================
// Private Methods
// =============================================================================

// sum returns the salted digest of the JSON form of value.
func (d *digester) sum(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", werror.Wrap(err, "error encoding a planned value")
	}
	mac := hmac.New(sha256.New, d.salt)
	mac.Write(data)
	return "sha256:" + hex.EncodeToString(mac.Sum(nil)), nil
}

// isSecret reports whether text holds a registered secret.
// It also looks inside JSON and base64 text, because a secret has another form there.
func (d *digester) isSecret(text string, depth int) bool {
	if strings.Contains(text, scrubbedMarker) || d.scrub(text) != text {
		return true
	}
	if depth >= maxEncodedDepth {
		return false
	}
	if strings.ContainsAny(text, `{["`) {
		if nested, err := decodeJSON([]byte(text)); err == nil && d.holdsSecret(nested, depth+1) {
			return true
		}
	}
	if len(text) < minBase64Length {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(text)
	return err == nil && d.isSecret(string(decoded), depth+1)
}

// holdsSecret reports whether a decoded JSON value holds a registered secret in a key or a leaf.
func (d *digester) holdsSecret(value any, depth int) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			if d.isSecret(key, depth) || d.holdsSecret(item, depth) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return d.holdsSecret(item, depth) })
	case json.Number:
		return d.isSecret(typed.String(), maxEncodedDepth)
	case string:
		return d.isSecret(typed, depth)
	}
	return false
}

// apply returns value without its sensitive parts, and adds the name of each removed part.
// A mark that does not fit the structure of the value removes the whole value.
func (r *redaction) apply(value any, marks masks, path string) any {
	if marks.coverAll(value) {
		return r.remove(path)
	}
	switch typed := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(typed))
		for _, key := range sortedKeys(typed) {
			name := r.digester.scrub(key)
			result[name] = r.apply(typed[key], marks.field(key), joinPath(path, name))
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for i, item := range typed {
			result[i] = r.apply(item, marks.element(i), path+"["+strconv.Itoa(i)+"]")
		}
		return result
	case json.Number, string:
		if r.digester.holdsSecret(typed, 0) {
			return r.remove(path)
		}
	}
	return value
}

// remove adds the name of one removed attribute and returns the label that takes its place.
func (r *redaction) remove(path string) string {
	r.names = append(r.names, path)
	return redactedValueLabel
}

// coverAll reports whether the marks make the whole value sensitive.
func (m masks) coverAll(value any) bool {
	return covers(m.exact, value) || slices.ContainsFunc(m.loose, func(mark any) bool { return covers(mark, value) })
}

// field returns the marks of one map entry.
func (m masks) field(key string) masks {
	var next masks
	if fields, ok := m.exact.(map[string]any); ok {
		next.exact = fields[key]
	}
	for _, mark := range m.loose {
		if fields, ok := mark.(map[string]any); ok {
			next.loose = append(next.loose, fields[key])
		}
	}
	return next
}

// element returns the marks of one list element. The loose marks of all elements apply to each element.
func (m masks) element(index int) masks {
	var next masks
	if items, ok := m.exact.([]any); ok && index < len(items) {
		next.exact = items[index]
	}
	for _, mark := range m.loose {
		if items, ok := mark.([]any); ok {
			next.loose = append(next.loose, items...)
		}
	}
	return next
}

// =============================================================================
// Helpers
// =============================================================================

// newSalt returns a random salt in hexadecimal form.
func newSalt() (string, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", werror.Wrap(err, "error making the salt of the plan record")
	}
	return hex.EncodeToString(salt), nil
}

// covers reports whether one mark makes the whole value sensitive.
func covers(mark, value any) bool {
	switch mark.(type) {
	case bool:
		return mark == true
	case map[string]any:
		_, ok := value.(map[string]any)
		return !ok && hasMark(mark)
	case []any:
		_, ok := value.([]any)
		return !ok && hasMark(mark)
	}
	return false
}

// hasMark reports whether a mark contains true at any depth.
func hasMark(mark any) bool {
	switch typed := mark.(type) {
	case bool:
		return typed
	case map[string]any:
		for _, item := range typed {
			if hasMark(item) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(typed, hasMark)
	}
	return false
}

// decodeJSON decodes one JSON document and keeps each number in its text form.
func decodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, werror.Wrap(err, "error decoding JSON")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, werror.Errorf("the text has more than one JSON document")
	}
	return value, nil
}

// joinPath adds a field name to an attribute path.
func joinPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

// sortedKeys returns the keys of a map in alphabetical order.
func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
