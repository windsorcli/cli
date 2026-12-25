package v1alpha1_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/windsorcli/cli/api/v1alpha1"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBlueprintConfigMaps_UnmarshalYAML(t *testing.T) {
	t.Parallel()

	decode := func(t *testing.T, doc string) (v1alpha1.Blueprint, error) {
		t.Helper()
		var bp v1alpha1.Blueprint
		err := yaml.Unmarshal([]byte(doc), &bp)
		return bp, err
	}

	t.Run("ReadsTheFlatForm", func(t *testing.T) {
		t.Parallel()

		// Given an entry whose values are all scalars
		doc := "configMaps:\n  settings:\n    DOMAIN: example.com\n    PORT: 8080\n    files: x\n"

		// When the blueprint is read
		bp, err := decode(t, doc)

		// Then each scalar becomes a string key, and files stays a plain key
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := map[string]string{"DOMAIN": "example.com", "PORT": "8080", "files": "x"}
		if !maps.Equal(bp.ConfigMaps["settings"], want) {
			t.Errorf("Expected %v, got %v", want, bp.ConfigMaps["settings"])
		}
	})

	t.Run("ReadsTheDataForm", func(t *testing.T) {
		t.Parallel()

		// Given an entry with its keys under data
		doc := "configMaps:\n  settings:\n    data:\n      DOMAIN: example.com\n      PORT: 8080\n"

		// When the blueprint is read
		bp, err := decode(t, doc)

		// Then the data keys become the entry
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := map[string]string{"DOMAIN": "example.com", "PORT": "8080"}
		if !maps.Equal(bp.ConfigMaps["settings"], want) {
			t.Errorf("Expected %v, got %v", want, bp.ConfigMaps["settings"])
		}
	})

	t.Run("ReadsAnEmptyDataFormAsAnEmptyEntry", func(t *testing.T) {
		t.Parallel()

		// Given an entry with an empty data key
		doc := "configMaps:\n  settings:\n    data:\n"

		// When the blueprint is read
		bp, err := decode(t, doc)

		// Then the entry has no keys
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if entry, ok := bp.ConfigMaps["settings"]; !ok || len(entry) != 0 {
			t.Errorf("Expected an empty settings entry, got %v (present=%v)", entry, ok)
		}
	})

	t.Run("ReadsBothFormsInOneBlueprint", func(t *testing.T) {
		t.Parallel()

		// Given one flat entry and one data entry
		doc := "configMaps:\n  old:\n    A: a\n  new:\n    data:\n      B: b\n"

		// When the blueprint is read
		bp, err := decode(t, doc)

		// Then each entry keeps its own keys
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if bp.ConfigMaps["old"]["A"] != "a" || bp.ConfigMaps["new"]["B"] != "b" {
			t.Errorf("Expected old.A=a and new.B=b, got %v", bp.ConfigMaps)
		}
	})

	t.Run("EmptyEntryGivesEmptyData", func(t *testing.T) {
		t.Parallel()

		// Given an empty entry and an entry with empty data
		doc := "configMaps:\n  empty: {}\n  nodata:\n    data: {}\n"

		// When the blueprint is read
		bp, err := decode(t, doc)

		// Then both entries exist with no keys
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		for _, name := range []string{"empty", "nodata"} {
			entry, ok := bp.ConfigMaps[name]
			if !ok || entry == nil || len(entry) != 0 {
				t.Errorf("Expected %s to be an empty map, got %v (present=%v)", name, entry, ok)
			}
		}
	})

	t.Run("RejectsFluxSystemKeys", func(t *testing.T) {
		t.Parallel()

		for _, key := range []string{"files", "namespaces", "input"} {
			t.Run(key, func(t *testing.T) {
				t.Parallel()

				// Given a data entry that also sets a flux system key
				doc := "configMaps:\n  settings:\n    data:\n      A: a\n    " + key + ": [x]\n"
				if key == "input" {
					doc = "configMaps:\n  settings:\n    data:\n      A: a\n    input: x\n"
				}

				// When the blueprint is read
				_, err := decode(t, doc)

				// Then the error names the key
				if err == nil || !strings.Contains(err.Error(), "cannot have "+key) {
					t.Errorf("Expected a 'cannot have %s' error, got %v", key, err)
				}
			})
		}
	})

	t.Run("RejectsAFilesListWithoutData", func(t *testing.T) {
		t.Parallel()

		// Given an entry that sets only a files list
		doc := "configMaps:\n  scripts:\n    files: [automations/*.py]\n"

		// When the blueprint is read
		_, err := decode(t, doc)

		// Then the entry reads as the new form and files is refused
		if err == nil || !strings.Contains(err.Error(), "cannot have files") {
			t.Errorf("Expected a 'cannot have files' error, got %v", err)
		}
	})

	t.Run("RejectsUnknownKeyInDataForm", func(t *testing.T) {
		t.Parallel()

		// Given a data entry with an extra key
		doc := "configMaps:\n  settings:\n    data:\n      A: a\n    extra: b\n"

		// When the blueprint is read
		_, err := decode(t, doc)

		// Then the error names the unknown key
		if err == nil || !strings.Contains(err.Error(), `unknown key "extra"`) {
			t.Errorf("Expected an unknown key error, got %v", err)
		}
	})

	t.Run("OmittedFieldStaysNil", func(t *testing.T) {
		t.Parallel()

		// Given a blueprint with no configMaps
		doc := "kind: Blueprint\n"

		// When the blueprint is read
		bp, err := decode(t, doc)

		// Then ConfigMaps is nil
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if bp.ConfigMaps != nil {
			t.Errorf("Expected nil ConfigMaps, got %v", bp.ConfigMaps)
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

func TestIsFlatConfigMapEntry(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		entry map[string]any
		want  bool
	}{
		{"Scalars", map[string]any{"A": "a", "B": uint64(1), "C": true}, true},
		{"MapValue", map[string]any{"data": map[string]any{"A": "a"}}, false},
		{"ListValue", map[string]any{"files": []any{"x"}}, false},
		{"EmptyData", map[string]any{"data": nil}, false},
		{"Empty", map[string]any{}, false},
		{"Nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Given a raw entry
			// When it is classified
			got := v1alpha1.IsFlatConfigMapEntry(tc.entry)

			// Then the result matches the form
			if got != tc.want {
				t.Errorf("Expected %v, got %v", tc.want, got)
			}
		})
	}
}
