// The input_test file tests the checks of the input directory.
// It uses the plan command because each check runs before the first request to the cluster.

package directory_test

import (
	"os"
	"strings"
	"testing"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
)

// =============================================================================
// Test Setup
// =============================================================================

// source returns the first source of the input.
func (s *setup) source() *outcomev1.BlueprintSource {
	return &s.input.Blueprint.Sources[0]
}

// expectNoRequest fails when the run sent a request to the cluster or the registry.
func expectNoRequest(t *testing.T, s *setup) {
	t.Helper()
	if requests := s.cluster.Requests(); len(requests) != 0 {
		t.Errorf("expected no request to the cluster, got %v", requests)
	}
	if pulls := s.registry.Pulls(); pulls != 0 {
		t.Errorf("expected no pull, got %d", pulls)
	}
}

// configMaps returns one ConfigMap with the name settings for the given namespaces.
func configMaps(namespaces ...string) map[string]outcomev1.BlueprintConfigMap {
	return map[string]outcomev1.BlueprintConfigMap{
		"settings": {Namespaces: namespaces, Data: map[string]string{"color": "blue"}},
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestPlan_InputInvalid(t *testing.T) {
	cases := []struct {
		name   string
		change func(s *setup)
		text   string
	}{
		{"SchemaVersion", func(s *setup) { s.input.SchemaVersion = 2 },
			"has the schema version 2, but this version of windsor reads the schema version 1."},
		{"NoContextName", func(s *setup) { s.input.Context.Name = "" },
			"input.json has no context name or no context ID."},
		{"NoContextID", func(s *setup) { s.input.Context.ID = "" },
			"input.json has no context name or no context ID."},
		{"ContextNameIsNoLabel", func(s *setup) { s.input.Context.Name = "a b" },
			`The context has the name or ID "a b", which Kubernetes does not accept as a label value.`},
		{"SourceName", func(s *setup) { s.source().Name = "Core_1" },
			`The input has a source with the name "Core_1", which is not valid.`},
		{"TwoSources", func(s *setup) {
			s.input.Blueprint.Sources = append(s.input.Blueprint.Sources, *s.source())
		}, "The input has two sources with the name core."},
		{"SourceWithoutURL", func(s *setup) { s.source().URL = "" }, "The source core has no URL."},
		{"SourceURL", func(s *setup) { s.source().URL = "https://git.example.test/%zz" },
			"The URL of the source core is not valid."},
		{"OCISourceWithoutDigest", func(s *setup) { s.source().Digest = "" },
			"The OCI source core has no digest."},
		{"OCISourceWithBadDigest", func(s *setup) { s.source().Digest = "sha256:123" },
			"The OCI source core has a digest that is not a sha256 digest."},
		{"OCISourceWithTwoDigests", func(s *setup) {
			s.source().URL += "@sha256:" + strings.Repeat("a", 64)
		}, "The OCI source core has another digest in its URL than in its digest field."},
		{"KustomizationName", func(s *setup) { s.layer().Name = "Apps_1" },
			`The input has a Kustomization with the name "Apps_1", which is not valid.`},
		{"TwoKustomizations", func(s *setup) {
			s.input.Blueprint.Kustomize = append(s.input.Blueprint.Kustomize, *s.layer())
		}, "The input has two Kustomizations with the name apps."},
		{"UnknownSource", func(s *setup) { s.layer().Source = "other" },
			`The Kustomization apps has the source "other", which the blueprint does not have.`},
		{"Interval", func(s *setup) { s.layer().Interval = "soon" },
			`"soon", which is not a valid duration.`},
		{"NegativeTimeout", func(s *setup) { s.layer().Timeout = "-5m" },
			`"-5m", which is not a valid duration.`},
		{"DeleteTimeout", func(s *setup) { s.layer().DeleteTimeout = "0s" },
			`"0s", which is not a valid duration.`},
		{"EmptyPatch", func(s *setup) { s.layer().Patches = []outcomev1.BlueprintPatch{{}} },
			"The Kustomization apps has an empty patch."},
		{"SecretOfAnUnknownKustomization", func(s *setup) {
			s.secrets = []outcomev1.Secret{dbSecret()}
			s.secrets[0].Kustomization = "other"
		}, `The Secret db is for the Kustomization "other", which the blueprint does not have.`},
		{"SecretWithoutAName", func(s *setup) {
			s.secrets = []outcomev1.Secret{dbSecret()}
			s.secrets[0].Name = ""
		}, "The Kustomization apps has a Secret without a name."},
		{"PreviousSecretWithoutANamespace", func(s *setup) {
			s.input.PreviousSecrets = []outcomev1.ObjectName{{Name: "db"}}
		}, "previousSecrets has an entry without a name or a namespace."},
		{"TwoSecretsInOneNamespace", func(s *setup) {
			s.secrets = []outcomev1.Secret{dbSecret(), dbSecret()}
		}, "Two Kustomizations have the Secret db in the namespace apps."},
		{"TwoConfigMapsInOneNamespace", func(s *setup) {
			s.layer().ConfigMaps = configMaps("apps")
			other := *s.layer()
			other.Name = "other"
			s.input.Blueprint.Kustomize = append(s.input.Blueprint.Kustomize, other)
		}, "Two Kustomizations have the ConfigMap settings in the namespace apps."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Given an input with one fault
			s := newSetup(t)
			c.change(s)

			// When windsor plans
			document, err := s.tryPlan(t)

			// Then the plan names the fault and sends no request
			expectFailure(t, document, err, outcomev1.ClassInputInvalid, c.text)
			expectNoRequest(t, s)
		})
	}

	t.Run("RefusesACredentialInTheURLAndDoesNotShowIt", func(t *testing.T) {
		// Given a source with a user and a password in its URL
		s := newSetup(t)
		s.source().URL = "https://robot:invented-url-password@git.example.test/core.git"

		// When windsor plans
		document, err := s.tryPlan(t)

		// Then the error names the source and not the password
		expectFailure(t, document, err, outcomev1.ClassInputInvalid,
			"The URL of the source core has a user and a password, which must be in the Secret that secretName names.")
		if text := document.Error.Message + s.out.String() + err.Error(); strings.Contains(text, "invented-url") {
			t.Errorf("expected no password, got %s", text)
		}
	})
}

func TestPlan_InputFiles(t *testing.T) {
	salt := "ZXhhbXBsZS1zYWx0LW9mLTMyLWJ5dGVzLW9ubHktMDE="
	cases := []struct {
		name    string
		file    string
		content string
		text    string
	}{
		{"InputIsNotJSON", "input.json", "{", "input.json is not valid JSON for this schema"},
		{"InputHasAWrongType", "input.json", `{"schemaVersion":1,"prune":"yes"}`,
			"input.json is not valid JSON for this schema"},
		{"SecretsIsNotJSON", "secrets.json", `{"invented-file-secret"`,
			"secrets.json is not valid JSON for this schema."},
		{"SecretsHasAWrongType", "secrets.json",
			`{"schemaVersion":1,"salt":"` + salt + `","secrets":"invented-file-secret"}`,
			"secrets.json is not valid JSON for this schema."},
		{"SecretsHasAnotherSchemaVersion", "secrets.json", `{"schemaVersion":3,"salt":"` + salt + `","secrets":[]}`,
			"secrets.json has the schema version 3, but this version of windsor reads the schema version 1."},
		{"SaltIsShort", "secrets.json", `{"schemaVersion":1,"salt":"c2hvcnQ=","secrets":[]}`,
			"The salt in secrets.json does not have 32 bytes."},
		{"KubeconfigIsNotValid", "kubeconfig", "invented-file-secret: [", "The kubeconfig file is not valid."},
		{"KubeconfigHasNoCluster", "kubeconfig", "apiVersion: v1\nkind: Config\n",
			"The kubeconfig file is not valid."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Given an input directory with a file that is not valid
			s := newSetup(t)
			s.write(t)
			if err := os.WriteFile(s.path("input/"+c.file), []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}

			// When windsor plans
			document, err := s.runPlan(t)

			// Then the plan names the file and does not show its content
			expectFailure(t, document, err, outcomev1.ClassInputInvalid, c.text)
			expectNoRequest(t, s)
			if text := document.Error.Message + s.out.String(); strings.Contains(text, "invented-file-secret") {
				t.Errorf("expected no content of the file, got %s", text)
			}
		})
	}

	for file, text := range map[string]string{
		"input.json": "windsor cannot read input.json",
		"kubeconfig": "The input directory has no kubeconfig file.",
	} {
		t.Run("FailsWithout_"+file, func(t *testing.T) {
			// Given an input directory without a file that windsor needs
			s := newSetup(t)
			s.write(t)
			if err := os.Remove(s.path("input/" + file)); err != nil {
				t.Fatal(err)
			}

			// When windsor plans
			document, err := s.runPlan(t)

			// Then the plan names the file
			expectFailure(t, document, err, outcomev1.ClassInputInvalid, text)
			expectNoRequest(t, s)
		})
	}
}
