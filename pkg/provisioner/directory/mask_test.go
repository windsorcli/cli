// The mask_test file tests that a secret value never reaches the outcome file, the output, or the error.
// The cluster and the registry repeat a form of a secret value, and windsor must remove the message.

package directory_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/integration/fakes"
)

// =============================================================================
// Test Setup
// =============================================================================

// removed is the message that replaces a text with a secret value.
const removed = "message removed: it contains a secret value"

// echo makes the API server repeat a text when windsor writes a Kustomization.
func (s *setup) echo(text string) {
	s.cluster.Fail(func(r fakes.Request) error {
		if r.Verb == "patch" && r.Resource == "kustomizations" {
			return apierrors.NewBadRequest("invalid object: " + text)
		}
		return nil
	})
}

// inJSON returns a value as it is inside a JSON string.
func inJSON(t *testing.T, value string) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Trim(string(data), `"`)
}

// expectNoText fails when one of the parts is in the outcome file, the output, or the error.
func expectNoText(t *testing.T, s *setup, document *outcomev1.Document, err error, parts ...string) {
	t.Helper()
	data, failed := json.Marshal(document)
	if failed != nil {
		t.Fatal(failed)
	}
	texts := map[string]string{"document": string(data), "output": s.out.String()}
	if err != nil {
		texts["error"] = err.Error()
	}
	for name, text := range texts {
		for _, part := range parts {
			if strings.Contains(text, part) {
				t.Errorf("expected no %q in the %s, got %s", part, name, text)
			}
		}
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestApply_Masks(t *testing.T) {
	const (
		plain    = `pa"ss<w&rd/+ 1`
		lines    = "first-invented-line\nsecond-invented-line\n  third-invented-line\n"
		inList   = `{"users":[{"name":"db","tokens":["short","list-item-secret"]}],"nested":[["deep-list-secret"]]}`
		shortest = "pw1"
	)
	cases := []struct {
		name  string
		value string
		echo  string
	}{
		{"PlainValue", plain, plain},
		{"ShortValue", shortest, shortest},
		{"Base64", plain, base64.StdEncoding.EncodeToString([]byte(plain))},
		{"Base64WithoutPadding", plain, base64.RawStdEncoding.EncodeToString([]byte(plain))},
		{"Base64ForURLs", plain, base64.URLEncoding.EncodeToString([]byte(plain))},
		{"JSONEscaped", plain, inJSON(t, plain)},
		{"JSONEscapedWithoutHTML", plain, `pa\"ss<w&rd/+ 1`},
		{"URLQuery", plain, url.QueryEscape(plain)},
		{"URLPath", plain, url.PathEscape(plain)},
		{"URLUserInfo", plain, strings.TrimPrefix(url.UserPassword("", plain).String(), ":")},
		{"GoQuoted", "invented\a\x7fvalue", `invented\a\x7fvalue`},
		{"GoQuotedToASCII", "invented\u200bvalue", `invented\u200bvalue`},
		{"JSONInJSON", plain, inJSON(t, inJSON(t, plain))},
		{"AllLines", lines, lines},
		{"OneLine", lines, "second-invented-line"},
		{"OneLineWithSpacesAtItsStart", lines, "third-invented-line"},
		{"Base64OfOneLine", lines, base64.StdEncoding.EncodeToString([]byte("second-invented-line"))},
		{"LinesInOneLine", lines, "first-invented-line second-invented-line third-invented-line"},
		{"ItemOfAList", inList, "list-item-secret"},
		{"ItemOfAListInAList", inList, "deep-list-secret"},
		{"Base64OfAnItemOfAList", inList, base64.StdEncoding.EncodeToString([]byte("list-item-secret"))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Given an API server that repeats a form of a secret value in an error
			s := newSetup(t)
			s.secrets = []outcomev1.Secret{dbSecret()}
			s.secrets[0].Data = map[string]string{"value": c.value}
			s.plan(t)
			s.echo(c.echo)

			// When windsor applies
			document, err := s.tryApply(t)

			// Then the message is removed from the outcome, the output, and the error
			expectFailure(t, document, err, outcomev1.ClassWriteRefused, removed)
			expectNoText(t, s, document, err, c.echo)
		})
	}

	t.Run("KeepsAMessageWithoutASecretValue", func(t *testing.T) {
		// Given an API server that repeats a short line of a secret value with more than one line
		s := newSetup(t)
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.secrets[0].Data = map[string]string{"value": "short\n" + lines}
		s.plan(t)
		s.echo("a short text")

		// When windsor applies
		document, err := s.tryApply(t)

		// Then the message stays
		expectFailure(t, document, err, outcomev1.ClassWriteRefused, "a short text")
	})

	t.Run("RemovesAHealthMessage", func(t *testing.T) {
		// Given a Kustomization that Flux cannot build, with a secret value in the message
		s := newSetup(t)
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.layer().Timeout = "50ms"
		s.now = step(10 * time.Second)
		s.plan(t)
		s.cluster.Break("apps", "build failed: invented-password is not valid")

		// When windsor applies
		document, err := s.tryApply(t)

		// Then the health and the output do not have the value
		expectFailure(t, document, err, outcomev1.ClassNotReady, "Kustomization apps is not ready after")
		if health := layerOf(t, document, "apps").Health; health == nil || health.Message != removed {
			t.Errorf("expected a removed message, got %+v", health)
		}
		expectNoText(t, s, document, err, "invented-password")
	})

	t.Run("RemovesAHealthReason", func(t *testing.T) {
		// Given a Kustomization that is not ready, with a secret value as the reason
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.layer().Timeout = "50ms"
		s.now = step(10 * time.Second)
		s.plan(t)
		s.cluster.Break("apps", "the build failed")
		s.cluster.After(func(r fakes.Request) {
			if r.Verb != "patch" || r.Resource != "kustomizations" {
				return
			}
			s.cluster.Change(t, "Kustomization", fluxNamespace, "apps", func(object *unstructured.Unstructured) {
				conditions, _, _ := unstructured.NestedSlice(object.Object, "status", "conditions")
				for _, condition := range conditions {
					condition.(map[string]any)["reason"] = "invented-password"
				}
				_ = unstructured.SetNestedSlice(object.Object, conditions, "status", "conditions")
			})
		})

		// When windsor applies
		document, err := s.tryApply(t)

		// Then the outcome, the output, and the error do not have the value
		expectFailure(t, document, err, outcomev1.ClassNotReady, "")
		expectNoText(t, s, document, err, "invented-password")
	})
}

func TestPlan_Masks(t *testing.T) {
	t.Run("RemovesABuildFailure", func(t *testing.T) {
		// Given an artifact whose build error repeats a secret value
		s := newSetup(t)
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.pushFiles(t, fakes.File{
			Name:    "kustomize/apps/kustomization.yaml",
			Content: "resources: [invented-password.yaml]\n",
		})

		// When a plan runs
		document := s.plan(t)

		// Then the warning does not have the value
		if !bytes.Contains(s.out.Bytes(), []byte(removed)) {
			t.Errorf("expected a removed message, got %s", s.out.String())
		}
		expectNoText(t, s, document, nil, "invented-password")
	})

	t.Run("RemovesTheQueryOfASourceURL", func(t *testing.T) {
		// Given a Git source with a token in the query of its URL
		s := newSetup(t)
		s.input.Blueprint.Sources[0] = outcomev1.BlueprintSource{
			Name: "core",
			URL:  "https://git.example.test/core?access_token=invented-token#invented-part",
			Ref:  &outcomev1.BlueprintReference{Branch: "main"},
		}

		// When windsor plans
		document := s.plan(t)

		// Then the outcome has the URL without the query
		if actual := document.Sources[0].URL; actual != "https://git.example.test/core" {
			t.Errorf("expected the URL without its query, got %s", actual)
		}
		expectNoText(t, s, document, nil, "invented-token", "invented-part")
	})

	t.Run("RemovesTheLoginOfARegistry", func(t *testing.T) {
		// Given a login for the registry, and an API server that repeats its password
		s := newSetup(t)
		s.login(t, `{"auths":{"`+s.registry.Host+`":{"auth":"`+
			base64.StdEncoding.EncodeToString([]byte("windsor:invented-login"))+`"}}}`)
		s.cluster.Fail(func(r fakes.Request) error {
			if r.Resource == "configmaps" {
				return apierrors.NewBadRequest("invented-login")
			}
			return nil
		})

		// When a plan runs
		document, err := s.tryPlan(t)

		// Then the message is removed
		expectFailure(t, document, err, outcomev1.ClassInternal, removed)
		expectNoText(t, s, document, err, "invented-login")
	})
}
