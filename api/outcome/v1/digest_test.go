// The digest tests pin the digests of the documents in testdata.
// A reader in another repository computes the same values, so a change here breaks that reader.

package outcomev1_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
)

// =============================================================================
// Test Setup
// =============================================================================

// documentFiles are the outcome documents in testdata.
var documentFiles = []string{
	"plan-no-deletes.json", "plan-one-delete.json", "plan-build-failed.json",
	"apply-succeeded.json", "apply-not-ready.json",
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readDocument(t *testing.T, name string) *outcomev1.Document {
	t.Helper()
	var doc outcomev1.Document
	if err := json.Unmarshal(readTestdata(t, name), &doc); err != nil {
		t.Fatal(err)
	}
	return &doc
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestDigest(t *testing.T) {
	t.Run("OrdersKeysAsUTF16AndKeepsHTMLCharacters", func(t *testing.T) {
		// Given two values that differ only in the order of their keys
		var a, b any
		_ = json.Unmarshal([]byte(`{"b":"<&>","a":[1,2.5,1e21,true,null],"\ud83d\ude00":1,"\ufb33":2}`), &a)
		_ = json.Unmarshal([]byte(`{"\ufb33":2,"\ud83d\ude00":1,"a":[1,2.5,1e21,true,null],"b":"<&>"}`), &b)

		// When each is hashed
		first, errA := outcomev1.Digest(a)
		second, errB := outcomev1.Digest(b)

		// Then the digests are equal
		if errA != nil || errB != nil || first != second {
			t.Errorf("Expected equal digests, got %s (%v) and %s (%v)", first, errA, second, errB)
		}
	})

	t.Run("ReturnsErrorForAValueWithoutJSON", func(t *testing.T) {
		if _, err := outcomev1.Digest(func() {}); err == nil {
			t.Error("Expected an error for a function value")
		}
	})
}

func TestInputDigest(t *testing.T) {
	t.Run("MatchesTheDigestOfTheExample", func(t *testing.T) {
		got, err := outcomev1.InputDigest(readTestdata(t, "input.json"), readTestdata(t, "secrets.json"))
		if err != nil {
			t.Fatal(err)
		}
		want := "sha256:a00333a4cc3c3eee9d1f191c2cbfb6193d473a2aab53ab2d8051dc3860be9428"
		if got != want {
			t.Errorf("Expected %s, got %s", want, got)
		}
	})

	t.Run("ChangesWithASecretValueAndWithAnUnknownField", func(t *testing.T) {
		// Given an input, and copies with another secret value and with a field of a later version
		input := []byte(`{"schemaVersion":1}`)
		secrets := func(value string) []byte {
			return []byte(`{"salt":"c2FsdA==","secrets":[{"name":"a","data":{"k":"` + value + `"}}]}`)
		}
		base, _ := outcomev1.InputDigest(input, secrets("one"))
		value, _ := outcomev1.InputDigest(input, secrets("two"))
		field, _ := outcomev1.InputDigest([]byte(`{"schemaVersion":1,"later":true}`), secrets("one"))

		// Then each has its own digest
		if base == "" || base == value || base == field || value == field {
			t.Errorf("Expected three digests, got %q, %q and %q", base, value, field)
		}
	})

	t.Run("ReturnsErrorsWithoutTheFileContent", func(t *testing.T) {
		good := []byte(`{}`)
		cases := map[string][2][]byte{
			"InputSyntax":   {[]byte(`{"hunter2-value`), nil},
			"InputTrailing": {[]byte(`{} "hunter2-value"`), nil},
			"SecretsSyntax": {good, []byte(`{"secrets": hunter2-value}`)},
			"SaltEncoding":  {good, []byte(`{"salt":"hunter2-value!","secrets":[]}`)},
			"EntryType":     {good, []byte(`{"salt":"","secrets":["hunter2-value"]}`)},
			"DataType":      {good, []byte(`{"salt":"","secrets":[{"data":"hunter2-value"}]}`)},
			"ValueType":     {good, []byte(`{"salt":"","secrets":[{"data":{"k":["hunter2-value"]}}]}`)},
		}
		for name, files := range cases {
			_, err := outcomev1.InputDigest(files[0], files[1])
			if err == nil {
				t.Errorf("%s: expected an error", name)
				continue
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s: the error has file content: %v", name, err)
			}
		}
	})
}

func TestPlanDigest(t *testing.T) {
	for _, name := range documentFiles {
		t.Run("MatchesTheDigestIn/"+name, func(t *testing.T) {
			doc := readDocument(t, name)
			got, err := outcomev1.PlanDigest(doc)
			if err != nil {
				t.Fatal(err)
			}
			if got != doc.PlanDigest {
				t.Errorf("Expected %s, got %s", doc.PlanDigest, got)
			}
		})
	}
}

func TestInventoryDigest(t *testing.T) {
	t.Run("IgnoresTheOrder", func(t *testing.T) {
		ids := []string{"b_x__Service", "a_x_apps_Deployment"}
		first, _ := outcomev1.InventoryDigest(ids)
		second, _ := outcomev1.InventoryDigest([]string{ids[1], ids[0]})
		if first == "" || first != second {
			t.Errorf("Expected equal digests, got %q and %q", first, second)
		}
		if ids[0] != "b_x__Service" {
			t.Error("Expected the argument to keep its order")
		}
	})
}
