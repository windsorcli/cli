// The digester makes the salted digests of a plan record.
// It provides the redaction that keeps sensitive values out of each digest.
// Terraform marks a value as sensitive in its plan document, and the secret finder finds the values of the cli.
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

// digester makes digests with one salt.
type digester struct {
	salt    []byte
	secrets SecretFinder
}

// masks holds the sensitive marks for one value.
// exact is the mark of the value. loose is the mark of the prior value, which can have another element order.
type masks struct {
	exact any
	loose []any
}

// redaction collects the names of the attributes that one digest leaves out.
// hidden names the attributes that it removes without a mark or a secret.
type redaction struct {
	digester *digester
	hidden   []string
	names    []string
}

// savedDigest is a digest of the saved record and the names of the attributes that it leaves out.
type savedDigest struct {
	digest string
	hidden []string
}

// digestFunc makes a digest without the hidden attributes, and returns the names of all the removed ones.
type digestFunc func(hidden []string) (string, []string, error)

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
	if strings.Contains(text, scrubbedMarker) || d.secrets.HoldsSecret(text) {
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
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		if !strings.ContainsRune(text, base64.StdPadding) {
			encoding = encoding.WithPadding(base64.NoPadding)
		}
		if decoded, err := encoding.DecodeString(text); err == nil && d.isSecret(string(decoded), depth+1) {
			return true
		}
	}
	return false
}

// name returns a text that the record holds in plain form, without the registered secrets in it.
func (d *digester) name(text string) string {
	scrubbed := d.secrets.ScrubSecrets(text)
	if d.secrets.HoldsSecret(scrubbed) {
		return redactedValueLabel
	}
	return scrubbed
}

// address returns the address of a change without registered secrets.
// It leaves out the instance keys when one holds a secret in an encoded form.
func (d *digester) address(text string) string {
	name := d.name(text)
	if name != redactedValueLabel {
		return name
	}
	resource, _, _ := strings.Cut(text, "[")
	return d.name(resource) + "[" + redactedValueLabel + "]"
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
	if marks.coverAll(value) || slices.Contains(r.hidden, path) {
		return r.remove(path)
	}
	switch typed := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(typed))
		for _, key := range sortedKeys(typed) {
			name := r.digester.name(key)
			for _, taken := result[name]; taken; _, taken = result[name] {
				name += "+"
			}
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

// replacePaths returns the attribute paths that cause a replacement, without their sensitive parts.
// A path stops at a value that is sensitive as a whole, because its keys are sensitive too.
func (r *redaction) replacePaths(value any, marks masks) []any {
	paths, _ := value.([]any)
	result := make([]any, 0, len(paths))
	for _, item := range paths {
		steps, _ := item.([]any)
		path := make([]any, 0, len(steps))
		current := marks
		for _, step := range steps {
			next, name := current.step(step)
			if name == "" || current.whole() {
				path = append(path, redactedValueLabel)
				break
			}
			path = append(path, r.digester.name(name))
			current = next
		}
		result = append(result, path)
	}
	return result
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

// whole reports whether a mark is true for the value itself and not only for a part of it.
func (m masks) whole() bool {
	return m.exact == true || slices.Contains(m.loose, any(true))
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

// step returns the marks and the name of one step in an attribute path.
// The name is empty when the step is not a field or an index.
func (m masks) step(step any) (masks, string) {
	switch typed := step.(type) {
	case string:
		return m.field(typed), typed
	case json.Number:
		if index, err := strconv.Atoi(typed.String()); err == nil && index >= 0 {
			return m.element(index), typed.String()
		}
	}
	return masks{}, ""
}

// =============================================================================
// Helpers
// =============================================================================

// matchSaved returns the digest of a value. A run with a narrow scope can know fewer secrets than the saved run.
// It thus tries again without the attributes that a saved digest leaves out, when the first digest is not saved.
// It uses the second digest only when that one is equal to the saved digest.
func matchSaved(saved []savedDigest, sum digestFunc) (string, []string, error) {
	digest, names, err := sum(nil)
	if err != nil || slices.ContainsFunc(saved, func(item savedDigest) bool { return item.digest == digest }) {
		return digest, names, err
	}
	for _, item := range saved {
		if len(item.hidden) == 0 {
			continue
		}
		again, hidden, err := sum(item.hidden)
		if err != nil {
			return "", nil, err
		}
		if again == item.digest {
			return again, hidden, nil
		}
	}
	return digest, names, nil
}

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
