// The digest file computes the digests of schema version 1. Each digest is the SHA-256 of canonical JSON,
// as RFC 8785 defines it, so another program can compute the same value.

package outcomev1

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Public Methods
// =============================================================================

// Digest returns the SHA-256 of the canonical JSON of value, with the prefix sha256:.
func Digest(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	var generic any
	if err := json.Unmarshal(data, &generic); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := writeCanonical(&out, generic); err != nil {
		return "", err
	}
	sum := sha256.Sum256(out.Bytes())
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// InputDigest returns the digest of the contents of input.json and secrets.json. Pass nil secrets when
// the directory has no secrets.json. A keyed hash replaces each secret value, so the digest does not
// show it. The digest covers fields that this version does not know. An error never has file content.
func InputDigest(input, secrets []byte) (string, error) {
	var in any
	if err := decodeOne(input, &in); err != nil {
		return "", werror.Errorf("input.json %w", err)
	}
	entries := []any{}
	if secrets != nil {
		var file struct {
			Salt    string `json:"salt"`
			Secrets []any  `json:"secrets"`
		}
		if err := decodeOne(secrets, &file); err != nil {
			return "", werror.Errorf("secrets.json %w", err)
		}
		salt, err := base64.StdEncoding.DecodeString(file.Salt)
		if err != nil {
			return "", werror.New("secrets.json has a salt that is not base64", "", nil)
		}
		for i, item := range file.Secrets {
			if err := hashValues(item, salt); err != nil {
				return "", werror.Errorf("secrets.json entry %d %w", i, err)
			}
			entries = append(entries, item)
		}
	}
	return Digest(map[string]any{"input": in, "secrets": entries})
}

// PlanDigest returns the digest of the changes and the Kustomizations of doc. It leaves out the applied
// and health fields, so an apply can compute it before it writes and compare it with the plan.
func PlanDigest(doc *Document) (string, error) {
	changes := append([]Change{}, doc.Changes...)
	for i := range changes {
		changes[i].Applied = nil
	}
	kustomizations := append([]Kustomization{}, doc.Kustomizations...)
	for i := range kustomizations {
		kustomizations[i].Health = nil
	}
	return Digest(map[string]any{
		"schemaVersion":  doc.SchemaVersion,
		"inputDigest":    doc.InputDigest,
		"changes":        changes,
		"kustomizations": kustomizations,
	})
}

// InventoryDigest returns the digest of the object identifiers of a Flux inventory, in any order.
func InventoryDigest(ids []string) (string, error) {
	sorted := append([]string{}, ids...)
	slices.Sort(sorted)
	return Digest(sorted)
}

// =============================================================================
// Private Methods
// =============================================================================

// decodeOne decodes data, which MUST hold exactly one JSON value. Its errors leave out the content.
func decodeOne(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(target); err != nil {
		return werror.New("is not valid JSON", "", nil)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return werror.New("has more than one JSON value", "", nil)
	}
	return nil
}

// hashValues replaces each value in the data of a secret entry with its HMAC-SHA-256 under salt.
func hashValues(entry any, salt []byte) error {
	secret, ok := entry.(map[string]any)
	if !ok {
		return werror.New("is not an object", "", nil)
	}
	raw, found := secret["data"]
	if !found {
		return nil
	}
	data, ok := raw.(map[string]any)
	if !ok {
		return werror.New("has data that is not an object", "", nil)
	}
	for name, value := range data {
		text, ok := value.(string)
		if !ok {
			return werror.New("has a value that is not a string", "", nil)
		}
		mac := hmac.New(sha256.New, salt)
		mac.Write([]byte(text))
		data[name] = "hmac-sha256:" + hex.EncodeToString(mac.Sum(nil))
	}
	return nil
}

// writeCanonical writes value, which json.Unmarshal made, as RFC 8785 JSON.
func writeCanonical(out *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case string:
		writeString(out, v)
	case float64:
		out.WriteString(formatNumber(v))
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeCanonical(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		names := make([]string, 0, len(v))
		for name := range v {
			names = append(names, name)
		}
		slices.SortFunc(names, compareUTF16)
		out.WriteByte('{')
		for i, name := range names {
			if i > 0 {
				out.WriteByte(',')
			}
			writeString(out, name)
			out.WriteByte(':')
			if err := writeCanonical(out, v[name]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return werror.Errorf("canonical JSON does not support %T", value)
	}
	return nil
}

// compareUTF16 compares two strings by UTF-16 code unit, as RFC 8785 sorts names.
func compareUTF16(a, b string) int {
	return slices.CompareFunc(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)), cmp.Compare[uint16])
}

// writeString writes s as a JSON string with the escapes that RFC 8785 requires.
func writeString(out *bytes.Buffer, s string) {
	short := map[rune]string{'"': `\"`, '\\': `\\`, '\b': `\b`, '\t': `\t`, '\n': `\n`, '\f': `\f`, '\r': `\r`}
	out.WriteByte('"')
	for _, r := range s {
		if escape, ok := short[r]; ok {
			out.WriteString(escape)
		} else if r < 0x20 {
			fmt.Fprintf(out, `\u%04x`, r)
		} else {
			out.WriteRune(r)
		}
	}
	out.WriteByte('"')
}

// formatNumber formats f as ECMAScript does.
func formatNumber(f float64) string {
	if f == 0 {
		return "0"
	}
	if abs := math.Abs(f); abs >= 1e-6 && abs < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, 64), "e")
	return mantissa + "e" + exponent[:1] + strings.TrimLeft(exponent[1:], "0")
}
