package planrecord_test

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

const (
	registeredSecret = "hunter2-registered"
	unmarkedValue    = "sensitive-output-value"
)

var allHeader = planrecord.Header{
	FormatVersion: planrecord.FormatVersion, Context: "local", Scope: planrecord.Scope{Kind: planrecord.ScopeAll},
}

// newSecretFinder returns a shell that knows the registered secret and some sensitive values.
func newSecretFinder(sensitive ...string) *shell.DefaultShell {
	finder := shell.NewDefaultShell()
	finder.RegisterSecret(registeredSecret)
	for _, value := range sensitive {
		finder.RegisterSensitiveValue(value)
	}
	return finder
}

// newRecorder returns a recorder that knows the registered secret.
func newRecorder(t *testing.T) *planrecord.Recorder {
	t.Helper()
	recorder, err := planrecord.NewRecorder(newSecretFinder())
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	return recorder
}

// newRecorderLike returns a recorder that uses the salt of a record.
func newRecorderLike(t *testing.T, saved *planrecord.Record) *planrecord.Recorder {
	t.Helper()
	recorder, err := planrecord.NewRecorderFor(saved, newSecretFinder())
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	return recorder
}

// terraformBlueprint returns a blueprint with one Terraform component for each path.
func terraformBlueprint(paths ...string) *blueprintv1alpha1.Blueprint {
	bp := &blueprintv1alpha1.Blueprint{}
	for _, path := range paths {
		bp.TerraformComponents = append(bp.TerraformComponents, blueprintv1alpha1.TerraformComponent{Path: path})
	}
	return bp
}

// planDocument returns a plan document with the given JSON for resource_changes and output_changes.
func planDocument(resources, outputs string) []byte {
	return []byte(`{"format_version":"1.2","resource_changes":[` + resources + `],"output_changes":{` + outputs + `}}`)
}

// resourceChange returns a resource change with one action. extra is more JSON fields of the change.
func resourceChange(address, action, after, extra string) string {
	return `{"address":"` + address + `","change":{"actions":["` + action + `"],"after":` + after + extra + `}}`
}

// addPlan gives a plan document to the recorder and fails the test on an error.
func addPlan(t *testing.T, recorder *planrecord.Recorder, id string, document []byte) {
	t.Helper()
	if err := recorder.AddPlan(id, document); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

// build returns the record of a blueprint and fails the test on an error.
func build(t *testing.T, recorder *planrecord.Recorder, bp *blueprintv1alpha1.Blueprint) *planrecord.Record {
	t.Helper()
	record, err := recorder.Build(allHeader, bp)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	return record
}

// recordChanges returns the changes that one plan document gives, with the salt of saved when it is not nil.
func recordChanges(t *testing.T, saved *planrecord.Record, document []byte) *planrecord.Record {
	t.Helper()
	recorder := newRecorder(t)
	if saved != nil {
		recorder = newRecorderLike(t, saved)
	}
	addPlan(t, recorder, "app", document)
	return build(t, recorder, terraformBlueprint("app"))
}

// newWholeRunRecorder returns a recorder that also knows the unmarked value.
func newWholeRunRecorder(t *testing.T) *planrecord.Recorder {
	t.Helper()
	recorder, err := planrecord.NewRecorder(newSecretFinder(unmarkedValue))
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	return recorder
}

// buildWith returns a record of a resource, an output, a kustomization, and substitutions that hold both values.
func buildWith(t *testing.T, recorder *planrecord.Recorder, region, value string) *planrecord.Record {
	t.Helper()
	fields := `{"region":"` + region + `","items":[{"token":"` + value + `"}]}`
	addPlan(t, recorder, "app", planDocument(
		resourceChange("t.a", "create", fields, ""), `"url":{"actions":["create"],"after":`+fields+`}`,
	))
	bp := terraformBlueprint("app")
	bp.Substitutions = map[string]string{"region": region, "token": value}
	bp.Kustomizations = []blueprintv1alpha1.Kustomization{{Name: "dns", Substitutions: bp.Substitutions}}
	return build(t, recorder, bp)
}

// encode returns the JSON form of a record.
func encode(t *testing.T, record *planrecord.Record) string {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewRecorder(t *testing.T) {
	t.Run("GivesEachRecordItsOwnSalt", func(t *testing.T) {
		// Given one plan document
		document := planDocument(resourceChange("null_resource.a", "create", `{"name":"x"}`, ""), "")

		// When two recorders record it
		first, second := recordChanges(t, nil, document), recordChanges(t, nil, document)

		// Then the salts and the digests are different
		if first.Salt == second.Salt || len(first.Salt) < 40 {
			t.Errorf("expected two salts of 32 bytes, got %q and %q", first.Salt, second.Salt)
		}
		if first.Terraform[0].Changes[0].Digest == second.Terraform[0].Changes[0].Digest {
			t.Error("expected different digests")
		}
	})
}

func TestNewRecorderFor(t *testing.T) {
	t.Run("GivesTheSameDigestsAsTheSavedRecord", func(t *testing.T) {
		// Given a saved record
		document := planDocument(resourceChange("null_resource.a", "create", `{"name":"x"}`, ""), "")
		saved := recordChanges(t, nil, document)

		// When a recorder with its salt records the same document
		current := recordChanges(t, saved, document)

		// Then the records are the same
		if !reflect.DeepEqual(saved, current) {
			t.Errorf("expected %+v, got %+v", saved, current)
		}
	})

	t.Run("LeavesOutTheAttributesThatTheSavedRecordLeavesOut", func(t *testing.T) {
		// Given a saved record of a run that knows a sensitive value, and a recorder that does not know it
		saved := buildWith(t, newWholeRunRecorder(t), "eu", unmarkedValue)
		current := newRecorderLike(t, saved)

		// When the recorder records the same state
		record := buildWith(t, current, "eu", unmarkedValue)

		// Then the comparison finds no difference and the record names the same attributes
		if got := planrecord.Compare(saved, record); len(got) > 0 {
			t.Errorf("expected no difference, got %q", got)
		}
		if !reflect.DeepEqual(saved, record) {
			t.Errorf("expected %+v, got %+v", saved, record)
		}
	})

	t.Run("ReportsAnotherAttributeOfAChangeWithASensitiveValue", func(t *testing.T) {
		// Given a saved record of a run that knows a sensitive value, and a recorder that does not know it
		saved := buildWith(t, newWholeRunRecorder(t), "eu", unmarkedValue)
		current := newRecorderLike(t, saved)

		// When the recorder records another region
		record := buildWith(t, current, "us", unmarkedValue)

		// Then the comparison reports the resource, the output, the kustomization, and the shared values
		if got := planrecord.Compare(saved, record); len(got) != 4 {
			t.Errorf("expected 4 differences, got %q", got)
		}
	})

	t.Run("ReportsAValueThatTheSavedRecordCovers", func(t *testing.T) {
		// Given a saved record of a run that finds no sensitive value
		saved := buildWith(t, newRecorder(t), "eu", "first-value")
		current := newRecorderLike(t, saved)

		// When the recorder records another value
		record := buildWith(t, current, "eu", "other-value")

		// Then the comparison reports each item that has the value
		if got := planrecord.Compare(saved, record); len(got) != 4 {
			t.Errorf("expected 4 differences, got %q", got)
		}
	})

	for name, salt := range map[string]string{"RejectsTextThatIsNotBase64": "%%", "RejectsAnEmptySalt": ""} {
		t.Run(name, func(t *testing.T) {
			// Given a saved record with an invalid salt
			saved := &planrecord.Record{Salt: salt}

			// When a recorder uses it
			_, err := planrecord.NewRecorderFor(saved, newSecretFinder())

			// Then the constructor returns an error
			if err == nil {
				t.Error("expected an error, got nil")
			}
		})
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestRecorder_AddPlan(t *testing.T) {
	t.Run("RecordsEachActionInAddressOrder", func(t *testing.T) {
		// Given a plan with each type of change
		document := planDocument(strings.Join([]string{
			resourceChange("t.update", "update", `{}`, ""),
			resourceChange("t.create", "create", `{}`, ""),
			resourceChange("t.delete", "delete", `null`, ""),
			resourceChange("t.none", "no-op", `{}`, ""),
			resourceChange("data.t.read", "read", `{}`, ""),
			resourceChange("t.import", "no-op", `{}`, `,"importing":{"id":"1"}`),
			`{"address":"t.replace","change":{"actions":["delete","create"],"after":{}}}`,
			`{"address":"t.move","previous_address":"t.old","change":{"actions":["no-op"],"after":{}}}`,
			`{"address":"t.a","deposed":"ab12","change":{"actions":["delete"],"after":null}}`,
		}, ","), `"url":{"actions":["create"],"after":"x"},"same":{"actions":["no-op"],"after":"y"}`)

		// When the recorder records it
		record := recordChanges(t, nil, document)

		// Then each change has its address and action
		var got []string
		for _, change := range record.Terraform[0].Changes {
			got = append(got, change.Action+" "+change.Address)
		}
		want := []string{
			"create output.url", "delete t.a (deposed ab12)", "create t.create", "delete t.delete",
			"import t.import", "move t.move", "replace t.replace", "update t.update",
		}
		if !slices.Equal(got, want) {
			t.Errorf("expected %q, got %q", want, got)
		}
	})

	for name, document := range map[string]string{
		"RejectsTextThatIsNotJSON":      "Error: no plan",
		"RejectsTextAfterTheDocument":   `{"format_version":"1.2"} {}`,
		"RejectsADocumentWithNoVersion": `{"resource_changes":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			// Given a recorder
			recorder := newRecorder(t)

			// When it gets a document that is not a plan
			err := recorder.AddPlan("app", []byte(document))

			// Then AddPlan returns an error
			if err == nil {
				t.Error("expected an error, got nil")
			}
		})
	}
}

func TestRecorder_SensitiveValues(t *testing.T) {
	const canary = "canary-value"
	encoded := base64.StdEncoding.EncodeToString([]byte(registeredSecret))

	tests := []struct {
		name     string
		document func(value string) []byte
		values   [2]string
		want     []string
	}{
		{
			"AfterSensitiveAttribute",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "create", `{"password":"`+value+`","user":"u"}`,
					`,"after_sensitive":{"password":true}`), "")
			},
			[2]string{canary, "other"},
			[]string{"password"},
		},
		{
			"BeforeSensitiveAttribute",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "update", `{"password":"`+value+`"}`,
					`,"before_sensitive":{"password":true},"after_sensitive":{}`), "")
			},
			[2]string{canary, "other"},
			[]string{"password"},
		},
		{
			"NestedListElement",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "create", `{"env":[{"v":"a"},{"v":"`+value+`"}]}`,
					`,"after_sensitive":{"env":[{},{"v":true}]}`), "")
			},
			[2]string{canary, "other"},
			[]string{"env[1].v"},
		},
		{
			"SensitiveOutput",
			func(value string) []byte {
				return planDocument("", `"token":{"actions":["create"],"after":"`+value+`","after_sensitive":true}`)
			},
			[2]string{canary, "other"},
			nil,
		},
		{
			"RegisteredSecretInText",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "create", `{"url":"db://`+value+`@host"}`, ""), "")
			},
			[2]string{registeredSecret, "********"},
			[]string{"url"},
		},
		{
			"RegisteredSecretInJSONText",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "create", `{"doc":"{\"k\":\"`+value+`\"}"}`, ""), "")
			},
			[2]string{registeredSecret, registeredSecret + "x"},
			[]string{"doc"},
		},
		{
			"RegisteredSecretInBase64",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "create", `{"data":"`+value+`"}`, ""), "")
			},
			[2]string{encoded, base64.StdEncoding.EncodeToString([]byte(registeredSecret + "x"))},
			[]string{"data"},
		},
		{
			"RegisteredSecretInBase64InsideText",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "create", `{"doc":"auth: `+value+` end"}`, ""), "")
			},
			[2]string{encoded, base64.StdEncoding.EncodeToString([]byte("user:" + registeredSecret))},
			[]string{"doc"},
		},
		{
			"RegisteredSecretInHexadecimal",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "create", `{"doc":"key=`+value+`"}`, ""), "")
			},
			[2]string{hex.EncodeToString([]byte(registeredSecret)), hex.EncodeToString([]byte("x" + registeredSecret))},
			[]string{"doc"},
		},
		{
			"RegisteredSecretInAMapKey",
			func(value string) []byte {
				return planDocument(resourceChange("t.a", "create", `{"keys":{"`+value+`":{"v":"`+value+`"}}}`, ""), "")
			},
			[2]string{encoded, base64.StdEncoding.EncodeToString([]byte(registeredSecret + "x"))},
			[]string{"keys.(sensitive).v"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := recordChanges(t, nil, tt.document(tt.values[0]))
			second := recordChanges(t, first, tt.document(tt.values[1]))

			before, after := first.Terraform[0].Changes[0], second.Terraform[0].Changes[0]
			if before.Digest != after.Digest {
				t.Error("expected a digest that does not depend on the sensitive value")
			}
			if tt.want != nil && !slices.Equal(before.Sensitive, tt.want) {
				t.Errorf("expected the sensitive names %q, got %q", tt.want, before.Sensitive)
			}
			if len(before.Sensitive) != 1 {
				t.Errorf("expected one sensitive name, got %q", before.Sensitive)
			}
			if text := encode(t, first); strings.Contains(text, tt.values[0]) {
				t.Errorf("expected no sensitive value in the record, got %s", text)
			}
		})
	}

	t.Run("LeavesOutTheValueOfASensitiveOutput", func(t *testing.T) {
		// Given a plan that reads the value of a sensitive output in a plain attribute
		const output = "upstream-token"
		recorder, err := planrecord.NewRecorder(newSecretFinder(output))
		if err != nil {
			t.Fatal(err)
		}
		addPlan(t, recorder, "app", planDocument(resourceChange("t.a", "create", `{"token":"`+output+`"}`, ""), ""))

		// When the recorder builds the record
		record := build(t, recorder, terraformBlueprint("app"))

		// Then the record names the attribute only
		if got := record.Terraform[0].Changes[0].Sensitive; !slices.Equal(got, []string{"token"}) {
			t.Errorf("expected the sensitive name token, got %q", got)
		}
	})

	t.Run("KeepsEachAddressUniqueWithoutItsSecret", func(t *testing.T) {
		// Given two instances whose keys hold an encoded secret, and one other instance
		other := base64.StdEncoding.EncodeToString([]byte("user:" + registeredSecret))
		document := planDocument(strings.Join([]string{
			resourceChange(`t.a[\"`+encoded+`\"]`, "create", `{}`, ""),
			resourceChange(`t.a[\"`+other+`\"]`, "create", `{}`, ""),
			resourceChange(`t.a[\"plain\"]`, "create", `{}`, ""),
		}, ","), "")

		// When the recorder builds the record
		record := recordChanges(t, nil, document)

		// Then each address is unique and has no encoded secret
		var got []string
		for _, change := range record.Terraform[0].Changes {
			got = append(got, change.Address)
		}
		if want := []string{`t.a["plain"]`, "t.a[(sensitive)]", "t.a[(sensitive)] (2)"}; !slices.Equal(got, want) {
			t.Errorf("expected the addresses %q, got %q", want, got)
		}
	})

	t.Run("ComparesTheReplaceCausesWithoutTheirSecrets", func(t *testing.T) {
		// Given a replacement of a resource with a sensitive map and a plain attribute
		document := func(path string) []byte {
			return planDocument(resourceChange("t.a", "create", `{"env":{"k":"v"},"zone":"z","size":1}`,
				`,"after_sensitive":{"env":true},"replace_paths":[[`+path+`]]`), "")
		}
		digest := func(saved *planrecord.Record, path string) string {
			return recordChanges(t, saved, document(path)).Terraform[0].Changes[0].Digest
		}
		saved := recordChanges(t, nil, document(`"env","k"`))

		// When a sensitive key and when a plain attribute causes the replacement
		first, otherKey := saved.Terraform[0].Changes[0].Digest, digest(saved, `"env","other"`)
		zone, size := digest(saved, `"zone"`), digest(saved, `"size"`)

		// Then only the plain attributes change the digest
		if first != otherKey {
			t.Error("expected a digest that does not depend on the sensitive key")
		}
		if zone == first || zone == size {
			t.Error("expected another digest for another plain attribute")
		}
	})

	t.Run("OtherValuesChangeTheDigest", func(t *testing.T) {
		// Given a plan with a sensitive and a plain attribute
		document := func(user string) []byte {
			return planDocument(resourceChange("t.a", "create", `{"password":"p","user":"`+user+`"}`,
				`,"after_sensitive":{"password":true}`), "")
		}
		saved := recordChanges(t, nil, document("a"))

		// When only the plain attribute changes
		current := recordChanges(t, saved, document("b"))

		// Then the digest is different
		if saved.Terraform[0].Changes[0].Digest == current.Terraform[0].Changes[0].Digest {
			t.Error("expected different digests")
		}
	})
}

func TestRecorder_Build(t *testing.T) {
	created := planDocument(resourceChange("t.a", "create", `{}`, ""), "")
	unchanged := planDocument("", "")

	t.Run("GivesEachComponentItsResult", func(t *testing.T) {
		// Given a chain with a changed upstream and a component with a missing output
		recorder := newRecorder(t)
		bp := terraformBlueprint("network", "cluster", "app", "dns", "free")
		bp.TerraformComponents[1].DependsOn = []string{"network"}
		bp.TerraformComponents[2].DependsOn = []string{"cluster"}
		addPlan(t, recorder, "network", created)
		addPlan(t, recorder, "cluster", unchanged)
		addPlan(t, recorder, "app", created)
		recorder.AddReferences("dns", []string{"network"}, []string{"network.zone"})
		addPlan(t, recorder, "free", created)

		// When the recorder builds the record
		record := build(t, recorder, bp)

		// Then each component has the result that its upstreams give
		want := []planrecord.Result{
			planrecord.ResultFinal, planrecord.ResultProvisional, planrecord.ResultProvisional,
			planrecord.ResultUnknown, planrecord.ResultFinal,
		}
		for i, component := range record.Terraform {
			if component.Result != want[i] {
				t.Errorf("expected %s to be %s, got %s", component.ID, want[i], component.Result)
			}
		}
		if unknown := record.Terraform[3]; !slices.Equal(unknown.Unresolved, []string{"network.zone"}) ||
			len(unknown.Changes) != 0 {
			t.Errorf("expected an unknown component with no changes, got %+v", unknown)
		}
	})

	t.Run("MakesAComponentProvisionalWhenAnInputReadsAChangedUpstream", func(t *testing.T) {
		// Given a component that reads an output of a changed component with no dependsOn
		recorder := newRecorder(t)
		addPlan(t, recorder, "network", created)
		addPlan(t, recorder, "app", created)
		recorder.AddReferences("app", []string{"network"}, nil)

		// When the recorder builds the record
		record := build(t, recorder, terraformBlueprint("network", "app"))

		// Then the component is provisional
		if got := record.Terraform[1].Result; got != planrecord.ResultProvisional {
			t.Errorf("expected provisional, got %s", got)
		}
	})

	t.Run("MakesAComponentUnknownOnlyWhenItsPlanFails", func(t *testing.T) {
		// Given two components that miss an output, and only one of them has a plan
		recorder := newRecorder(t)
		recorder.AddReferences("network", nil, []string{"base.id"})
		recorder.AddFailure("network", errors.New("no value for a required variable"))
		recorder.AddReferences("app", nil, []string{"base.id"})
		addPlan(t, recorder, "app", created)

		// When the recorder builds the record
		record := build(t, recorder, terraformBlueprint("network", "app"))

		// Then only the component with no plan is unknown
		network, app := record.Terraform[0], record.Terraform[1]
		if network.Result != planrecord.ResultUnknown || !slices.Equal(network.Unresolved, []string{"base.id"}) {
			t.Errorf("expected an unknown component, got %+v", network)
		}
		if app.Result != planrecord.ResultFinal || len(app.Changes) != 1 || len(app.Unresolved) != 0 {
			t.Errorf("expected a final component with its change, got %+v", app)
		}
	})

	t.Run("RejectsAnUnreadablePlanAlsoWhenAnOutputIsMissing", func(t *testing.T) {
		// Given a component that misses an output and has a plan that Windsor cannot read
		recorder := newRecorder(t)
		broken := errors.New("show failed")
		recorder.AddReferences("app", nil, []string{"base.id"})
		recorder.AddUnreadablePlan("app", broken)

		// When the recorder builds the record
		_, err := recorder.Build(allHeader, terraformBlueprint("app"))

		// Then the error holds the cause
		var incomplete *planrecord.IncompleteError
		if !errors.As(err, &incomplete) || !errors.Is(err, broken) {
			t.Errorf("expected an incomplete record with its cause, got %v", err)
		}
	})

	t.Run("ReturnsTheComponentsWithNoPlan", func(t *testing.T) {
		// Given a component that failed and a component with no plan
		recorder := newRecorder(t)
		broken := errors.New("exit status 1")
		recorder.AddFailure("network", broken)
		recorder.AddFailure("network", errors.New("a later error"))

		// When the recorder builds the record
		_, err := recorder.Build(allHeader, terraformBlueprint("network", "app"))

		// Then the error names both components and holds the first cause
		var incomplete *planrecord.IncompleteError
		if !errors.As(err, &incomplete) || !slices.Equal(incomplete.Components, []string{"network", "app"}) {
			t.Fatalf("expected an incomplete record, got %v", err)
		}
		if !strings.Contains(err.Error(), "network, app") {
			t.Errorf("expected the component names in %q", err)
		}
	})

	t.Run("LeavesOutTheComponentsThatTheScopeOmits", func(t *testing.T) {
		// Given a scope with one Terraform component
		recorder := newRecorder(t)
		addPlan(t, recorder, "app", created)
		header := allHeader
		header.Scope = planrecord.Scope{Kind: planrecord.ScopeTerraform, Name: "app"}
		bp := terraformBlueprint("network", "app")
		bp.Kustomizations = []blueprintv1alpha1.Kustomization{{Name: "app"}}

		// When the recorder builds the record
		record, err := recorder.Build(header, bp)

		// Then the record has only that component
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(record.Terraform) != 1 || record.Terraform[0].ID != "app" || len(record.Kustomizations) != 0 {
			t.Errorf("expected only the app component, got %+v", record)
		}
	})

	t.Run("RecordsTheReferenceAndTheDigestOfEachSource", func(t *testing.T) {
		// Given a pinned source, a source with a digest in its URL, and a git source with credentials
		bp := &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{
			{Name: "core", Url: "oci://example.com/core:v1", Digest: "sha256:aaa"},
			{Name: "fixed", Url: "oci://example.com/fixed@sha256:bbb"},
			{
				Name: "git", Url: "https://user:pass@example.com/repo.git",
				Ref: blueprintv1alpha1.Reference{Tag: "v2", Branch: "main"},
			},
		}}

		// When the recorder builds the record
		record := build(t, newRecorder(t), bp)

		// Then each source has its reference and digest, and no credentials
		want := []planrecord.Source{
			{Name: "core", Reference: "oci://example.com/core:v1", Digest: "sha256:aaa"},
			{Name: "fixed", Reference: "oci://example.com/fixed@sha256:bbb", Digest: "sha256:bbb"},
			{Name: "git", Reference: "https://example.com/repo.git?ref=v2"},
		}
		if !slices.Equal(record.Sources, want) {
			t.Errorf("expected %+v, got %+v", want, record.Sources)
		}
	})

	for name, tt := range map[string]struct {
		address string
		want    string
	}{
		"KeepsAForcedGetter": {
			address: "git::https://user:pass@example.com/r.git//m?ref=v1",
			want:    "git::https://example.com/r.git//m?ref=v1",
		},
		"KeepsOnlyTheRefOfAQuery": {
			address: "https://example.com/r.zip?token=abc&ref=v1&sig=x",
			want:    "https://example.com/r.zip?ref=v1",
		},
		"RemovesAFragment":            {"https://example.com/r.git#pass", "https://example.com/r.git"},
		"RemovesTheUserOfAnSCPURL":    {"user:pass@example.com:org/r.git?ref=v1&token=abc", "example.com:org/r.git?ref=v1"},
		"KeepsTheDigestOfAPlainURL":   {"user:pass@example.com/r@sha256:aaa", "example.com/r@sha256:aaa"},
		"LabelsAnUnreadableURL":       {"https://user:pa%ss@example.com/r.git", "(sensitive)"},
		"LabelsAnUnreadableGetterURL": {"git::https://user:pa%ss@example.com/r.git", "git::(sensitive)"},
		"KeepsALocalPath":             {"./modules/app@v1", "./modules/app@v1"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a source and a component with the same address
			bp := terraformBlueprint("app")
			bp.TerraformComponents[0].Source = tt.address
			bp.Sources = []blueprintv1alpha1.Source{{Name: "source", Url: tt.address}}
			recorder := newRecorder(t)
			addPlan(t, recorder, "app", created)

			// When the recorder builds the record
			record := build(t, recorder, bp)

			// Then the record has the address without its credentials
			if got := record.Sources[0].Reference; got != tt.want {
				t.Errorf("expected the reference %q, got %q", tt.want, got)
			}
			if got := record.Terraform[0].Source; got != tt.want {
				t.Errorf("expected the component source %q, got %q", tt.want, got)
			}
		})
	}

	t.Run("DigestsKustomizationSpecsWithoutRegisteredSecrets", func(t *testing.T) {
		// Given a kustomization and shared substitutions that hold a registered secret
		blueprint := func(path, secret string) *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Substitutions: map[string]string{"shared": secret},
				Kustomizations: []blueprintv1alpha1.Kustomization{
					{Name: "dns", Path: path, Substitutions: map[string]string{"token": secret}},
				},
			}
		}
		saved := build(t, newRecorder(t), blueprint("a", registeredSecret))

		// When the secret changes, and when the path changes
		sameSpec := build(t, newRecorderLike(t, saved), blueprint("a", "x-"+registeredSecret))
		otherSpec := build(t, newRecorderLike(t, saved), blueprint("b", registeredSecret))

		// Then only the path changes the digest
		entry := saved.Kustomizations[0]
		if !slices.Equal(entry.Sensitive, []string{"Substitutions.token"}) {
			t.Errorf("expected the name of the secret field, got %q", entry.Sensitive)
		}
		if entry.Digest != sameSpec.Kustomizations[0].Digest || saved.Shared != sameSpec.Shared {
			t.Error("expected digests that do not depend on the secret")
		}
		if entry.Digest == otherSpec.Kustomizations[0].Digest {
			t.Error("expected another digest for another path")
		}
		if strings.Contains(encode(t, saved), registeredSecret) {
			t.Error("expected no registered secret in the record")
		}
	})
}
