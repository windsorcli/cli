package config_test

import (
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Setup
// =============================================================================

// resolverFunc adapts a function to ExpressionResolver.
type resolverFunc func(text string, scope map[string]any) (any, error)

// Evaluate calls f with the text and scope, ignoring the other arguments.
func (f resolverFunc) Evaluate(text string, _ string, scope map[string]any, _ bool) (any, error) {
	return f(text, scope)
}

// setupRedactor returns a redactor for a map in which every key is sensitive.
func setupRedactor(t *testing.T, values map[string]any) *config.SensitiveRedactor {
	t.Helper()
	paths := make([]string, 0, len(values))
	for key := range values {
		paths = append(paths, key)
	}
	return config.NewSensitiveRedactor(paths, values)
}

// =============================================================================
// Test Constructor
// =============================================================================

// TestNewContextRedactor covers which context, scope and expression values get hidden.
func TestNewContextRedactor(t *testing.T) {
	t.Run("HidesValuesOfTheContextAndOfEachScope", func(t *testing.T) {
		// Given a context value and a scope value at a sensitive path
		handler := config.NewMockConfigHandler()
		handler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"token": "context-secret"}, nil
		}
		handler.GetSensitivePathsFunc = func() []string { return []string{"token"} }

		// When a text contains both values
		redactor := config.NewContextRedactor(handler, nil, map[string]any{"token": "scope-secret"})
		got := redactor.RedactString("a context-secret b scope-secret c")

		// Then the redactor hides both
		if want := "a <sensitive> b <sensitive> c"; got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	})

	t.Run("KeepsScopeValuesWhenTheContextValuesFail", func(t *testing.T) {
		// Given a handler that cannot return the context values
		handler := config.NewMockConfigHandler()
		handler.GetContextValuesFunc = func() (map[string]any, error) { return nil, errors.New("no values") }
		handler.GetSensitivePathsFunc = func() []string { return []string{"token"} }

		// When a text contains the scope value
		got := config.NewContextRedactor(handler, nil, map[string]any{"token": "scope-secret"}).RedactString("a scope-secret")

		// Then the redactor hides it
		if want := "a <sensitive>"; got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	})

	t.Run("HidesTheResultOfAnExpression", func(t *testing.T) {
		// Given a context value whose expression gives a map, and a scope value whose expression gives a string
		handler := config.NewMockConfigHandler()
		handler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"token": "${credentials}"}, nil
		}
		handler.GetSensitivePathsFunc = func() []string { return []string{"token"} }
		scope := map[string]any{"token": "${env('TOKEN')}", "region": "scope-region"}
		resolver := resolverFunc(func(text string, got map[string]any) (any, error) {
			if got["region"] != "scope-region" {
				t.Errorf("expected the composed scope, got %v", got)
			}
			if text == "${credentials}" {
				return map[string]any{"key": "map-secret"}, nil
			}
			return "env-secret", nil
		})

		// When a text contains both results
		got := config.NewContextRedactor(handler, resolver, scope).RedactString("a map-secret b env-secret c")

		// Then the redactor hides both
		if want := "a <sensitive> b <sensitive> c"; got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	})

	t.Run("KeepsTheOtherValuesWhenAnExpressionFails", func(t *testing.T) {
		// Given one expression that fails and one plain value
		handler := config.NewMockConfigHandler()
		handler.GetSensitivePathsFunc = func() []string { return []string{"broken", "token"} }
		scope := map[string]any{"broken": "${missing()}", "token": "plain-secret"}
		resolver := resolverFunc(func(string, map[string]any) (any, error) { return nil, errors.New("no function") })

		// When a text contains the plain value and the expression
		got := config.NewContextRedactor(handler, resolver, scope).RedactString("a plain-secret b ${missing()}")

		// Then the redactor hides only the plain value
		if want := "a <sensitive> b ${missing()}"; got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	})

	t.Run("ReturnsANilRedactorThatChangesNothingWithoutAHandler", func(t *testing.T) {
		// Given no config handler
		redactor := config.NewContextRedactor(nil, nil, nil)

		// When the redactor receives a text and a resource
		text, resource := redactor.RedactString("text"), redactor.Redact(7)

		// Then both stay the same
		if redactor != nil || text != "text" || resource != 7 {
			t.Errorf("expected no change, got %q and %v", text, resource)
		}
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestSensitiveRedactor_RedactString covers the forms a value can take in text.
func TestSensitiveRedactor_RedactString(t *testing.T) {
	const secret = "s3cret>pass~word?"
	const lines = "first-line\n  second\"line\n\nthird<line\n"
	encode := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }

	tests := []struct {
		name  string
		value any
		text  string
		want  string
	}{
		{"WholeText", secret, secret, "<sensitive>"},
		{"WholeTextWithSpace", secret, secret + "\n", "<sensitive>"},
		{"ShortWholeText", "abc", "abc", "<sensitive>"},
		{"ShortValueInLongerText", "abc", "abcdef", "abcdef"},
		{"ShortWholeTextInBase64", "abc", encode("abc"), "<sensitive>"},
		{"LongerText", secret, "https://u:" + secret + "@host", "https://u:<sensitive>@host"},
		{"RepeatedValue", secret, secret + " and " + secret, "<sensitive> and <sensitive>"},
		{"OverlappingValue", "abab", "xabababty", "x<sensitive>ty"},
		{"Base64", secret, encode(secret), "<sensitive>"},
		{"Base64URLSafeWithoutPadding", secret, base64.RawURLEncoding.EncodeToString([]byte(secret)), "<sensitive>"},
		{"Base64OfLongerText", secret, encode("user:" + secret), "<sensitive>"},
		{"Base64OfLongerTextWithOffset", secret, encode("us:" + secret + ":end"), "<sensitive>"},
		{"Base64InLongerText", secret, "Basic " + encode("user:"+secret) + " end", "Basic <sensitive> end"},
		{"Base64InBase64", secret, encode(`{"auth":"` + encode("user:"+secret) + `"}`), "<sensitive>"},
		{"JSONEscapes", `quote"back\slash`, `{"a":"quote\"back\\slash"}`, `{"a":"<sensitive>"}`},
		{"JSONWithHTMLEscapes", "less<more", `{"a":"less\u003cmore"}`, `{"a":"<sensitive>"}`},
		{"Lines", lines, "a: |\n" + lines + "b: 1", "a: |\n<sensitive>\nb: 1"},
		{"IndentedLines", lines, "a:\n    first-line\n      second\"line\n\n    third<line\nb: 1", "a:\n    <sensitive>\nb: 1"},
		{"IndentedLinesInJSON", lines, `"a:\n    first-line\n      second\"line\n\n    third\u003cline\nb"`, `"a:\n    <sensitive>\nb"`},
		{"IndentedLinesInBase64", lines, encode("a:\n    first-line\n      second\"line\n\n    third<line\n"), "<sensitive>"},
		{"OneOfTheLines", lines, "first-line", "first-line"},
		{"Integer", 12345678, "pin 12345678", "pin <sensitive>"},
		{"LargeFloat", float64(12345678), "pin 12345678", "pin <sensitive>"},
		{"Boolean", true, "true", "true"},
		{"Expression", "${secret('a.b')}", "${secret('a.b')}", "${secret('a.b')}"},
		{"EmptyValue", "", "text", "text"},
		{"PublicText", secret, "terraform/cluster/aws-eks", "terraform/cluster/aws-eks"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given a redactor for one sensitive value
			redactor := setupRedactor(t, map[string]any{"value": tt.value})

			// When it redacts the text
			got := redactor.RedactString(tt.text)

			// Then only the sensitive part changes
			if got != tt.want {
				t.Errorf("expected %q, got %q", tt.want, got)
			}
		})
	}
}

// TestSensitiveRedactor_Redact checks that resources are redacted as copies.
func TestSensitiveRedactor_Redact(t *testing.T) {
	type item struct {
		Name    string
		Count   int
		Any     any
		Ptr     *string
		private string
	}

	t.Run("RedactsACopyOfNestedData", func(t *testing.T) {
		// Given nested data that contains sensitive values
		text := "x-secret-x"
		data := []item{{
			Name:    "secret",
			Count:   7391,
			Any:     map[string]any{"pin": 7391, "float": float64(7391), "list": []any{"secret", "public", nil, true}},
			Ptr:     &text,
			private: "kept",
		}}

		// When the redactor copies it
		got := setupRedactor(t, map[string]any{"a": "secret", "b": 7391}).Redact(data).([]item)

		// Then the copy hides them and the original stays the same
		redacted := "x-<sensitive>-x"
		want := []item{{
			Name:    "<sensitive>",
			Count:   7391,
			Any:     map[string]any{"pin": "<sensitive>", "float": "<sensitive>", "list": []any{"<sensitive>", "public", nil, true}},
			Ptr:     &redacted,
			private: "kept",
		}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("expected %+v, got %+v", want, got)
		}
		if data[0].Name != "secret" || text != "x-secret-x" || data[0].Any.(map[string]any)["pin"] != 7391 {
			t.Errorf("expected the original to stay the same, got %+v", data)
		}
	})

	t.Run("KeepsNilValues", func(t *testing.T) {
		// Given data with a nil pointer, a nil map, and a nil interface
		redactor := setupRedactor(t, map[string]any{"a": "secret"})
		data := map[string]any{"ptr": (*item)(nil), "map": map[string]string(nil), "nil": nil}

		// When the redactor copies the data and a nil resource
		got, gotNil := redactor.Redact(data), redactor.Redact(nil)

		// Then each nil stays
		if !reflect.DeepEqual(got, data) || gotNil != nil {
			t.Errorf("expected %v and nil, got %v and %v", data, got, gotNil)
		}
	})
}

// TestSensitiveRedactor_RedactError checks that a redacted error keeps its structure.
func TestSensitiveRedactor_RedactError(t *testing.T) {
	t.Run("HidesValuesAndKeepsTheErrorStructure", func(t *testing.T) {
		// Given a WindsorError whose remediation and cause contain a sensitive value
		err := werror.New("Compose failed.", "Change my-secret.", errors.New("cannot parse my-secret"))

		// When the redactor redacts it
		got := setupRedactor(t, map[string]any{"a": "my-secret"}).RedactError(err)

		// Then the WindsorError stays, and no text contains the value
		found := werror.Find(got)
		if found == nil || found.Remediation != "Change <sensitive>." {
			t.Fatalf("expected a redacted WindsorError, got %#v", got)
		}
		if crumbs := strings.Join(werror.Breadcrumbs(got), "|"); crumbs != "Compose failed.|cannot parse <sensitive>" {
			t.Errorf("unexpected breadcrumbs %q", crumbs)
		}
	})
}
