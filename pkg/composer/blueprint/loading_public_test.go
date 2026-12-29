package blueprint_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/blueprint"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestLoadBlueprint(t *testing.T) {
	t.Run("ComposesADefaultBlueprintWhenUninitializedIsAllowed", func(t *testing.T) {
		// Given a project with no template and no user blueprint, loaded the way init loads it
		f := newFixture(t)
		f.write(t, "windsor.yaml", "version: v1alpha1\n")
		if err := f.config.LoadConfig(); err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		h := blueprint.NewBlueprintHandler(f.runtime, f.artifact)
		h.SetAllowUninitialized(true)

		// When the blueprint is loaded
		if err := h.LoadBlueprint(); err != nil {
			t.Fatalf("LoadBlueprint: %v", err)
		}
		bp := h.Generate()

		// Then a default blueprint with no components is composed
		if bp.Metadata.Name != "default" || len(bp.Kustomizations) != 0 || len(bp.TerraformComponents) != 0 {
			t.Errorf("expected an empty default blueprint, got %+v", bp)
		}
	})

	t.Run("FailsForAContextWithNoBlueprintSource", func(t *testing.T) {
		// Given a context that init did not finish: values but no template and no user blueprint
		f := newFixture(t)
		f.write(t, "windsor.yaml", "version: v1alpha1\n")
		f.write(t, "contexts/local/values.yaml", "platform: incus\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails and tells the operator to run init
		if err == nil || !strings.Contains(err.Error(), "has no blueprint") {
			t.Fatalf("expected an uninitialized context error, got %v", err)
		}
		if hint := hintOf(err); !strings.Contains(hint, "windsor init") {
			t.Errorf("expected a hint to run windsor init, got %q", hint)
		}
	})

	t.Run("SkipValidationLoadsAContextWithNoBlueprintSource", func(t *testing.T) {
		// Given a context that init did not finish, loaded the way teardown commands load it
		f := newFixture(t)
		f.write(t, "windsor.yaml", "version: v1alpha1\n")
		f.write(t, "contexts/local/values.yaml", "platform: incus\n")
		if err := f.config.LoadConfig(); err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		h := blueprint.NewBlueprintHandler(f.runtime, f.artifact)
		h.SetSkipValidation(true)

		// When the blueprint is loaded
		err := h.LoadBlueprint()

		// Then the load succeeds, so destroy, down, and unlock still run
		if err != nil {
			t.Fatalf("expected no error with validation skipped, got %v", err)
		}
	})

	t.Run("LoadsAUserBlueprintWithoutATemplate", func(t *testing.T) {
		// Given a context with blueprint.yaml and no template
		f := newFixture(t)
		f.write(t, "windsor.yaml", "version: v1alpha1\n")
		f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: local\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load succeeds
		if err != nil {
			t.Fatalf("expected no error for an initialized context, got %v", err)
		}
	})

	t.Run("ComposesTheLocalTemplateWithoutAUserBlueprint", func(t *testing.T) {
		// Given a template and no user blueprint
		f := newFixture(t)
		f.project(t)

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the blueprint is named for the context and installs the template source
		if bp.Metadata.Name != "local" || bp.Metadata.Description != "Blueprint for the local context" {
			t.Errorf("unexpected metadata %+v", bp.Metadata)
		}
		if len(bp.Sources) != 1 || bp.Sources[0].Name != "template" || !bp.Sources[0].Install.IsInstalled() {
			t.Errorf("expected one installed template source, got %+v", bp.Sources)
		}
		if bp.ConfigMaps["values-common"]["CONTEXT"] != "local" {
			t.Errorf("expected values-common CONTEXT=local, got %v", bp.ConfigMaps)
		}
	})

	t.Run("EvaluatesExpressionsAgainstContextValues", func(t *testing.T) {
		// Given a template component whose input references the platform
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/blueprint.yaml", blueprintHeader+"metadata:\n  name: template\nterraform:\n- path: network\n  inputs:\n    platform: ${platform}\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the input holds the context's platform
		if got := component(bp, "network"); got == nil || got.Inputs["platform"] != "docker" {
			t.Errorf("expected platform input docker, got %+v", got)
		}
	})

	t.Run("IncludesOnlyFacetsWhoseConditionHolds", func(t *testing.T) {
		// Given one facet for the docker platform and one for aws
		f := newFixture(t)
		f.project(t)
		f.facet(t, "docker", "when: platform == 'docker'\nkustomize:\n- name: on-docker\n  path: docker\n")
		f.facet(t, "aws", "when: platform == 'aws'\nkustomize:\n- name: on-aws\n  path: aws\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then only the docker facet contributes
		if kustomization(bp, "on-docker") == nil || kustomization(bp, "on-aws") != nil {
			t.Errorf("expected only on-docker, got %+v", bp.Kustomizations)
		}
	})

	t.Run("FailsWithARequirementsErrorWhenARequiredValueIsUnset", func(t *testing.T) {
		// Given an active facet that requires dns.domain, which the context does not set
		f := newFixture(t)
		f.project(t)
		f.facet(t, "dns", "requires:\n- paths: [dns.domain]\n  message: Set a DNS domain.\nkustomize:\n- name: dns\n  path: dns\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then a RequirementsError names the path and carries the facet's message
		var reqErr *blueprint.RequirementsError
		if !errors.As(err, &reqErr) {
			t.Fatalf("expected a RequirementsError, got %v", err)
		}
		if !strings.Contains(err.Error(), "dns.domain") || !strings.Contains(err.Error(), "Set a DNS domain.") {
			t.Errorf("expected the path and message in %q", err.Error())
		}
	})

	t.Run("LoadsWhenRequiredValuesAreSet", func(t *testing.T) {
		// Given a facet that requires dns.domain, which the context sets
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/local/values.yaml", "platform: docker\ndns:\n  domain: test\n")
		f.facet(t, "dns", "requires:\n- paths: [dns.domain]\nkustomize:\n- name: dns\n  path: dns\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the facet contributes
		if kustomization(bp, "dns") == nil {
			t.Errorf("expected the dns kustomization, got %+v", bp.Kustomizations)
		}
	})

	t.Run("ExposesFacetConfigBlocksToExpressions", func(t *testing.T) {
		// Given a facet with a config block that a substitution references
		f := newFixture(t)
		f.project(t)
		f.facet(t, "net", "config:\n- name: net\n  value:\n    cidr: 10.0.0.0/16\nkustomize:\n- name: k\n  path: k\n  substitutions:\n    cidr: ${net.cidr}\n")

		// When the blueprint is loaded
		h := f.mustLoad(t)

		// Then the substitution holds the block value, and the config scope holds the block
		if got := kustomization(h.Generate(), "k").Substitutions["cidr"]; got != "10.0.0.0/16" {
			t.Errorf("expected cidr 10.0.0.0/16, got %q", got)
		}
		if got := h.GetConfigScope()["net"]; !reflect.DeepEqual(got, map[string]any{"cidr": "10.0.0.0/16"}) {
			t.Errorf("expected the net block in the config scope, got %v", got)
		}
	})

	t.Run("MergesALaterFacetWithTheMergeStrategy", func(t *testing.T) {
		// Given an option facet that merges into a kustomization a base facet declares
		f := newFixture(t)
		f.project(t)
		f.facet(t, "base", "kustomize:\n- name: k\n  path: base\n  components: [x]\n")
		f.facet(t, "option-extra", "kustomize:\n- name: k\n  path: extra\n  strategy: merge\n  components: [y]\n")

		// When the blueprint is loaded
		got := kustomization(f.mustLoad(t).Generate(), "k")

		// Then the components union and the later path wins
		if got.Path != "extra" || !reflect.DeepEqual(got.Components, []string{"x", "y"}) {
			t.Errorf("expected path extra and components [x y], got %+v", got)
		}
	})

	t.Run("ReplacesAnEarlierComponentWithTheReplaceStrategy", func(t *testing.T) {
		// Given an option facet that replaces a terraform component a base facet declares
		f := newFixture(t)
		f.project(t)
		f.facet(t, "base", "terraform:\n- name: t\n  path: t\n  inputs:\n    a: 1\n")
		f.facet(t, "option-swap", "terraform:\n- name: t\n  path: t\n  strategy: replace\n  inputs:\n    b: 2\n")

		// When the blueprint is loaded
		got := component(f.mustLoad(t).Generate(), "t")

		// Then only the later inputs remain
		if !reflect.DeepEqual(got.Inputs, map[string]any{"b": uint64(2)}) {
			t.Errorf("expected inputs {b: 2}, got %#v", got.Inputs)
		}
	})

	t.Run("AppliesTheUserBlueprintLast", func(t *testing.T) {
		// Given a template kustomization and a user blueprint that extends it and adds one
		f := newFixture(t)
		f.project(t)
		f.facet(t, "base", "kustomize:\n- name: k\n  path: base\n  components: [x]\n")
		f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: mine\nsources:\n- name: template\nkustomize:\n- name: k\n  components: [z]\n- name: extra\n  path: extra\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the user components merge in and the user kustomization is added
		if got := kustomization(bp, "k"); got == nil || got.Path != "base" || !reflect.DeepEqual(got.Components, []string{"x", "z"}) {
			t.Errorf("expected k with path base and components [x z], got %+v", got)
		}
		if kustomization(bp, "extra") == nil {
			t.Errorf("expected the user's extra kustomization, got %+v", bp.Kustomizations)
		}
	})

	t.Run("FillsValuesFromTheSchemaDefaults", func(t *testing.T) {
		// Given a template schema with a default and a substitution that reads it
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/schema.yaml", "$schema: https://json-schema.org/draft/2020-12/schema\ntype: object\nproperties:\n  region:\n    type: string\n    default: us-east-1\n")
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n  substitutions:\n    region: ${region}\n")

		// When the blueprint is loaded
		got := kustomization(f.mustLoad(t).Generate(), "k").Substitutions["region"]

		// Then the substitution holds the schema default
		if got != "us-east-1" {
			t.Errorf("expected us-east-1, got %q", got)
		}
	})

	t.Run("BuildsConfigMapsFromValuesSubstitutions", func(t *testing.T) {
		// Given values with common and per-kustomization substitutions
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/local/values.yaml", "platform: docker\nsubstitutions:\n  common:\n    domain: example.com\n  k:\n    replicas: 2\n")
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then common values join values-common, and per-kustomization values get their own map
		if bp.ConfigMaps["values-common"]["domain"] != "example.com" {
			t.Errorf("expected domain in values-common, got %v", bp.ConfigMaps["values-common"])
		}
		if bp.ConfigMaps["values-k"]["replicas"] != "2" || kustomization(bp, "k").Substitutions["replicas"] != "2" {
			t.Errorf("expected replicas in values-k and on k, got %v / %v", bp.ConfigMaps["values-k"], kustomization(bp, "k").Substitutions)
		}
	})

	t.Run("RejectsASensitiveValueInASubstitution", func(t *testing.T) {
		// Given a sensitive schema property that a substitution references
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/schema.yaml", "$schema: https://json-schema.org/draft/2020-12/schema\ntype: object\nproperties:\n  token:\n    type: string\n    sensitive: true\n")
		f.write(t, "contexts/local/values.yaml", "platform: docker\ntoken: s3cr3t\n")
		f.facet(t, "leak", "kustomize:\n- name: leak\n  path: leak\n  substitutions:\n    t: ${token}\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails, names the sensitive property, and hints at the secrets: key
		if !strings.Contains(hintOf(err), "secrets: key") || !strings.Contains(err.Error(), `references sensitive property "token"`) {
			t.Errorf("expected a sensitive-property error, got %v", err)
		}
	})

	t.Run("RejectsASensitiveValueInsideASubstitutionExpression", func(t *testing.T) {
		// Given a substitution that uses a sensitive schema property inside a larger expression
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/schema.yaml", "$schema: https://json-schema.org/draft/2020-12/schema\ntype: object\nproperties:\n  hetzner:\n    type: object\n    properties:\n      token:\n        type: string\n        sensitive: true\n")
		f.write(t, "contexts/local/values.yaml", "platform: docker\nhetzner:\n  token: s3cr3t-token\n")
		f.facet(t, "leak", "kustomize:\n- name: leak\n  path: leak\n  substitutions:\n    auth: ${'Bearer ' + hetzner.token}\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails and names the sensitive property
		if err == nil || !strings.Contains(err.Error(), `references sensitive property "hetzner.token"`) {
			t.Errorf("expected a sensitive-property error, got %v", err)
		}
	})

	t.Run("RejectsASensitiveListItemInASubstitution", func(t *testing.T) {
		for name, tc := range map[string]struct{ value, want string }{
			"Property":      {"${users[0].password}", "users.0.password"},
			"Item":          {"${codes[0]}", "codes.0"},
			"NestedList":    {"${users[0].keys[1].secret}", "users.0.keys.1.secret"},
			"Embedded":      {"https://api.example.com/${users[0].password}", "users.0.password"},
			"Concatenated":  {"${'Bearer ' + users[0].password}", "users.0.password"},
			"FunctionArg":   {"${upper(users[0].password)}", "users.0.password"},
			"Optional":      {"${users[0]?.password ?? ''}", "users.0.password"},
			"NegativeIndex": {"${codes[-1]}", "codes.*"},
			"ComputedIndex": {"${users[selected].password}", "users.*.password"},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a schema with sensitive list items and a substitution that reads one by index
				f := newFixture(t)
				f.project(t)
				f.write(t, "contexts/_template/schema.yaml", sensitiveListSchema)
				f.write(t, "contexts/local/values.yaml", sensitiveListValues)
				f.facet(t, "leak", "kustomize:\n- name: leak\n  path: leak\n  substitutions:\n    t: \""+tc.value+"\"\n")

				// When the blueprint is loaded
				_, err := f.load(t)

				// Then the load fails and names the sensitive list item
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("references sensitive property %q", tc.want)) {
					t.Errorf("expected a sensitive-property error for %q, got %v", tc.want, err)
				}
			})
		}
	})

	t.Run("AllowsAListItemThatIsNotExposed", func(t *testing.T) {
		for name, tc := range map[string]struct{ value, want string }{
			"PublicProperty": {"${users[0].name}", "ada"},
			"Condition":      {"${users[0].password != '' ? 'supplied' : 'generated'}", "supplied"},
			"PublicItem":     {"${zones[1]}", "zone-b"},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a schema with sensitive list items and a substitution that exposes none of them
				f := newFixture(t)
				f.project(t)
				f.write(t, "contexts/_template/schema.yaml", sensitiveListSchema)
				f.write(t, "contexts/local/values.yaml", sensitiveListValues)
				f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n  substitutions:\n    t: \""+tc.value+"\"\n")

				// When the blueprint is loaded
				got := kustomization(f.mustLoad(t).Generate(), "k").Substitutions["t"]

				// Then the substitution resolves
				if got != tc.want {
					t.Errorf("expected %q, got %q", tc.want, got)
				}
			})
		}
	})

	t.Run("RegistersSensitiveValuesWithTheShell", func(t *testing.T) {
		// Given a sensitive property set in values.yaml and a sensitive property set by facet config
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/schema.yaml", "$schema: https://json-schema.org/draft/2020-12/schema\ntype: object\nproperties:\n  token:\n    type: string\n    sensitive: true\n  cdn:\n    type: object\n    properties:\n      key:\n        type: string\n        sensitive: true\n      zone:\n        type: string\n")
		f.write(t, "contexts/local/values.yaml", "platform: docker\ntoken: values-secret-1\n")
		f.facet(t, "cdn", "config:\n- name: cdn\n  value:\n    key: facet-secret-2\n    zone: example.com\n")
		var registered []string
		f.shell.RegisterSecretFunc = func(value string) { registered = append(registered, value) }

		// When the blueprint is loaded
		if _, err := f.load(t); err != nil {
			t.Fatalf("LoadBlueprint: %v", err)
		}

		// Then both sensitive values are registered and the plain value is not
		for _, want := range []string{"values-secret-1", "facet-secret-2"} {
			if !slices.Contains(registered, want) {
				t.Errorf("expected %q to be registered, got %v", want, registered)
			}
		}
		if slices.Contains(registered, "example.com") {
			t.Errorf("expected the plain value not to be registered, got %v", registered)
		}
	})

	t.Run("RejectsADependencyOnAnUnknownKustomization", func(t *testing.T) {
		// Given a kustomization that depends on one no source declares
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n  dependsOn: [missing]\n")

		// When the blueprint is loaded with validation skipped
		h := blueprint.NewBlueprintHandler(f.runtime, f.artifact)
		h.SetSkipValidation(true)
		_ = f.config.LoadConfig()
		err := h.LoadBlueprint()

		// Then composition still fails, because skipping validation covers only the backend check
		if err == nil || !strings.Contains(err.Error(), `depends on non-existent kustomization "missing"`) {
			t.Errorf("expected a dependency error, got %v", err)
		}
	})

	t.Run("RejectsABackendThatNamesNoComponent", func(t *testing.T) {
		// Given a template whose backend names a component that does not exist
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/blueprint.yaml", blueprintHeader+"metadata:\n  name: template\nbackend: missing\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails as an invalid blueprint
		if !errors.Is(err, blueprint.ErrBlueprintInvalid) {
			t.Errorf("expected ErrBlueprintInvalid, got %v", err)
		}
	})

	t.Run("AcceptsAnInvalidBackendWhenValidationIsSkipped", func(t *testing.T) {
		// Given a template whose backend names a component that does not exist
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/blueprint.yaml", blueprintHeader+"metadata:\n  name: template\nbackend: missing\n")
		if err := f.config.LoadConfig(); err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		h := blueprint.NewBlueprintHandler(f.runtime, f.artifact)
		h.SetSkipValidation(true)

		// When the blueprint is loaded
		err := h.LoadBlueprint()

		// Then the load succeeds
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("LoadsAnOCISourceAndTagsItsComponents", func(t *testing.T) {
		// Given a user blueprint that declares a published OCI source
		f := newFixture(t)
		f.project(t)
		f.publish(t, "oci://ghcr.io/acme/core:v1.0.0", map[string]string{
			"_template/blueprint.yaml":   blueprintHeader + "metadata:\n  name: core\n",
			"_template/facets/core.yaml": facetHeader + "metadata:\n  name: core\nkustomize:\n- name: from-core\n  path: core\n",
		})
		f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: local\nsources:\n- name: core\n  url: oci://ghcr.io/acme/core:v1.0.0\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the source's kustomization is composed and names its source
		if got := kustomization(bp, "from-core"); got == nil || got.Source != "core" {
			t.Errorf("expected from-core with source core, got %+v", got)
		}
	})

	t.Run("LoadsAnOCISourceThatTheTemplateListsWhenTheConfigRootIsTheTemplate", func(t *testing.T) {
		// Given a template that declares a published OCI source, loaded with the template as config root
		f := newFixture(t)
		f.project(t)
		f.runtime.ConfigRoot = f.runtime.TemplateRoot
		f.publish(t, "oci://ghcr.io/acme/core:v1.0.0", map[string]string{
			"_template/blueprint.yaml":   blueprintHeader + "metadata:\n  name: core\n",
			"_template/facets/core.yaml": facetHeader + "metadata:\n  name: core\nkustomize:\n- name: from-core\n  path: core\n",
		})
		f.write(t, "contexts/_template/blueprint.yaml", blueprintHeader+"metadata:\n  name: template\nsources:\n- name: core\n  url: oci://ghcr.io/acme/core:v1.0.0\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the source's kustomization is composed and names its source
		if got := kustomization(bp, "from-core"); got == nil || got.Source != "core" {
			t.Errorf("expected from-core with source core, got %+v", got)
		}
	})

	t.Run("SkipsTheSourcesThatTheTemplateListsWithoutAUserBlueprint", func(t *testing.T) {
		// Given a template that declares an OCI source nobody published, and no user blueprint
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/blueprint.yaml", blueprintHeader+"metadata:\n  name: template\nsources:\n- name: core\n  url: oci://ghcr.io/acme/core:v1.0.0\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load succeeds without pulling the source
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("FailsWhenAnOCISourceCannotBePulled", func(t *testing.T) {
		// Given a user blueprint that declares an OCI source nobody published
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: local\nsources:\n- name: core\n  url: oci://ghcr.io/acme/core:v1.0.0\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails while loading sources
		if err == nil || !strings.Contains(err.Error(), "failed to load sources") {
			t.Errorf("expected a source load error, got %v", err)
		}
	})

	t.Run("FailsWhenTheTemplateBlueprintIsMalformed", func(t *testing.T) {
		// Given a template blueprint that does not parse and no user blueprint
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/blueprint.yaml", "kind: [\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails, names the file, and hints at the YAML syntax
		if !strings.Contains(hintOf(err), "YAML syntax") || !strings.Contains(err.Error(), "blueprint.yaml is not valid YAML") {
			t.Errorf("expected a template parse error, got %v", err)
		}
	})

	t.Run("FailsWhenATemplateFacetIsMalformed", func(t *testing.T) {
		// Given a user blueprint with no sources and a template facet that does not parse
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: local\n")
		f.write(t, "contexts/_template/facets/bad.yaml", "kind: [\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails, names the facet file, and hints at the YAML syntax
		if !strings.Contains(hintOf(err), "YAML syntax") || !strings.Contains(err.Error(), "bad.yaml is not valid YAML") {
			t.Errorf("expected a facet parse error, got %v", err)
		}
	})

	t.Run("FailsWhenATemplateFeatureIsMalformed", func(t *testing.T) {
		// Given a template feature file that does not parse
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/features/bad.yaml", "kind: [\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails, names the feature file, and hints at the YAML syntax
		if !strings.Contains(hintOf(err), "YAML syntax") || !strings.Contains(err.Error(), "bad.yaml is not valid YAML") {
			t.Errorf("expected a feature parse error, got %v", err)
		}
	})

	t.Run("ComposesATemplateWithoutABlueprintFile", func(t *testing.T) {
		// Given a template that holds only a facet
		f := newFixture(t)
		f.write(t, "windsor.yaml", "version: v1alpha1\n")
		f.write(t, "contexts/local/values.yaml", "platform: docker\n")
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the facet's kustomization is composed
		if kustomization(bp, "k") == nil {
			t.Errorf("expected kustomization k, got %+v", bp.Kustomizations)
		}
	})
	t.Run("AppliesAStrategicMergePatchFromTheContextPatchesDirectory", func(t *testing.T) {
		// Given a kustomization and a strategic merge patch in the context patches directory
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")
		f.write(t, "contexts/local/patches/k/deployment.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the kustomization carries the patch without a target
		k := kustomization(bp, "k")
		if k == nil || len(k.Patches) != 1 {
			t.Fatalf("expected one patch on kustomization k, got %+v", k)
		}
		if !strings.Contains(k.Patches[0].Patch, "kind: Deployment") || k.Patches[0].Target != nil {
			t.Errorf("expected an untargeted Deployment patch, got %+v", k.Patches[0])
		}
	})

	t.Run("TurnsAJSON6902PatchFileIntoATargetedPatch", func(t *testing.T) {
		// Given a JSON 6902 patch file that names its target resource
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")
		f.write(t, "contexts/local/patches/k/replicas.yml", "kind: Deployment\nmetadata:\n  name: web\n  namespace: apps\npatches:\n- op: replace\n  path: /spec/replicas\n  value: 3\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the patch targets the named resource and holds only the operations
		k := kustomization(bp, "k")
		if k == nil || len(k.Patches) != 1 {
			t.Fatalf("expected one patch on kustomization k, got %+v", k)
		}
		target := k.Patches[0].Target
		if target == nil || target.Kind != "Deployment" || target.Name != "web" || target.Namespace != "apps" {
			t.Errorf("expected a target of Deployment apps/web, got %+v", target)
		}
		if !strings.Contains(k.Patches[0].Patch, "/spec/replicas") || strings.Contains(k.Patches[0].Patch, "metadata") {
			t.Errorf("expected only the patch operations, got %q", k.Patches[0].Patch)
		}
	})

	t.Run("KeepsAnOperationsListWithoutAKindAsAPlainPatch", func(t *testing.T) {
		// Given a patch file with a patches list but no kind
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")
		f.write(t, "contexts/local/patches/k/ops.yaml", "patches:\n- op: remove\n  path: /spec/replicas\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the file is kept whole as an untargeted patch
		k := kustomization(bp, "k")
		if k == nil || len(k.Patches) != 1 || k.Patches[0].Target != nil || !strings.HasPrefix(k.Patches[0].Patch, "patches:") {
			t.Errorf("expected the whole file as an untargeted patch, got %+v", k)
		}
	})

	t.Run("SkipsPatchFilesThatAreEmptyHiddenOrNotYAML", func(t *testing.T) {
		// Given a patch directory that holds only an empty file, a hidden file, a text file, and a subdirectory
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")
		f.write(t, "contexts/local/patches/k/empty.yaml", "  \n")
		f.write(t, "contexts/local/patches/k/._deployment.yaml", "kind: Deployment\n")
		f.write(t, "contexts/local/patches/k/notes.txt", "kind: Deployment\n")
		f.write(t, "contexts/local/patches/k/nested/deployment.yaml", "kind: Deployment\n")
		f.write(t, "contexts/local/patches/.hidden/deployment.yaml", "kind: Deployment\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the kustomization has no patches
		if k := kustomization(bp, "k"); k == nil || len(k.Patches) != 0 {
			t.Errorf("expected no patches on kustomization k, got %+v", k)
		}
	})

	t.Run("IgnoresAPatchDirectoryThatNamesNoKustomization", func(t *testing.T) {
		// Given a patch directory whose name matches no kustomization
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")
		f.write(t, "contexts/local/patches/missing/deployment.yaml", "kind: Deployment\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the load succeeds and no kustomization gets the patch
		if k := kustomization(bp, "k"); k == nil || len(k.Patches) != 0 {
			t.Errorf("expected no patches on kustomization k, got %+v", k)
		}
	})

	t.Run("FailsWhenAPatchFileIsMalformed", func(t *testing.T) {
		// Given a patch file that is not valid YAML
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n")
		f.write(t, "contexts/local/patches/k/bad.yaml", "kind: [unclosed\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails and names the patch file
		if err == nil || !strings.Contains(err.Error(), "bad.yaml") {
			t.Errorf("expected an error that names bad.yaml, got %v", err)
		}
	})

	t.Run("AcceptsFluxSystemSecretsThatHoldExpressions", func(t *testing.T) {
		// Given a flux system whose secrets hold a reference, an embedded reference, and a TLS pair
		f := newFixture(t)
		f.project(t)
		f.facet(t, "cdn", "flux:\n- name: cdn\n  install: {}\n  secrets:\n    creds:\n      data:\n        token: ${cdn.token ?? ''}\n        url: https://api.example.com/${cdn.token ?? ''}\n    web-tls:\n      type: kubernetes.io/tls\n      data:\n        tls.crt: ${cdn.crt ?? ''}\n        tls.key: ${cdn.key ?? ''}\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load succeeds
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("RejectsAFluxSystemSecretThatHoldsAPlaintextValue", func(t *testing.T) {
		// Given a flux system secret whose value is a literal
		f := newFixture(t)
		f.project(t)
		f.facet(t, "cdn", "flux:\n- name: cdn\n  install: {}\n  secrets:\n    creds:\n      data:\n        token: actual-secret-value\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails and the hint warns against a plaintext literal
		if err == nil || !strings.Contains(err.Error(), `must contain a complete ${...} expression, got "actual-secret-value"`) {
			t.Errorf("expected a plaintext-literal error, got %v", err)
		}
		if !strings.Contains(hintOf(err), "plaintext literal") {
			t.Errorf("expected a plaintext-literal hint, got %q", hintOf(err))
		}
	})

	t.Run("RejectsAFluxSystemSecretWithNoDataKeys", func(t *testing.T) {
		// Given a flux system secret that declares only namespaces
		f := newFixture(t)
		f.project(t)
		f.facet(t, "cdn", "flux:\n- name: cdn\n  install: {}\n  secrets:\n    creds:\n      namespaces: [system-dns]\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails and the hint shows the data form
		if err == nil || !strings.Contains(err.Error(), "no data keys") || !strings.Contains(hintOf(err), "data: {<key>: <ref>}") {
			t.Errorf("expected a no-data-keys error, got %v (hint %q)", err, hintOf(err))
		}
	})

	t.Run("RejectsAFluxSystemSecretWithAnUnsupportedType", func(t *testing.T) {
		// Given a flux system secret with a type that Windsor does not place
		f := newFixture(t)
		f.project(t)
		f.facet(t, "cdn", "flux:\n- name: cdn\n  install: {}\n  secrets:\n    token:\n      type: kubernetes.io/service-account-token\n      data:\n        token: ${cdn.token ?? ''}\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails and names the type
		if err == nil || !strings.Contains(err.Error(), `unsupported type "kubernetes.io/service-account-token"`) {
			t.Errorf("expected an unsupported-type error, got %v", err)
		}
	})

	t.Run("AcceptsFluxSystemSecretsThatReferenceSensitiveValuesOrCallSecret", func(t *testing.T) {
		// Given secrets that reference a sensitive property or call secret(), and a TLS pair split across two facets
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/_template/schema.yaml", "$schema: https://json-schema.org/draft/2020-12/schema\ntype: object\nproperties:\n  token:\n    type: string\n    sensitive: true\n")
		f.write(t, "contexts/local/values.yaml", "platform: docker\ntoken: s3cr3t\n")
		f.facet(t, "cdn", "flux:\n- name: cdn\n  install: {}\n  secrets:\n    creds:\n      data:\n        token: ${token}\n        hook: '${secret(\"Developer\", \"slack\", \"url\")}'\n    web-tls:\n      type: kubernetes.io/tls\n      data:\n        tls.crt: ${token}\n")
		f.facet(t, "cdn-key", "flux:\n- name: cdn\n  strategy: merge\n  secrets:\n    web-tls:\n      data:\n        tls.key: ${token}\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load succeeds
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("RejectsAFluxSystemSecretWithAnUnterminatedExpression", func(t *testing.T) {
		// Given a flux system secret whose expression has no closing brace
		f := newFixture(t)
		f.project(t)
		f.facet(t, "cdn", "flux:\n- name: cdn\n  install: {}\n  secrets:\n    creds:\n      data:\n        token: \"${cdn.token\"\n")

		// When the blueprint is loaded
		_, err := f.load(t)

		// Then the load fails and quotes the value
		if err == nil || !strings.Contains(err.Error(), `must contain a complete ${...} expression, got "${cdn.token"`) {
			t.Errorf("expected an unterminated-expression error, got %v", err)
		}
	})

	t.Run("ClearsTheSourceOfLocalTemplateComponents", func(t *testing.T) {
		// Given a local template facet with a terraform component and a kustomization
		f := newFixture(t)
		f.project(t)
		f.facet(t, "base", "terraform:\n- path: net\nkustomize:\n- name: k\n  path: k\n")

		// When the blueprint is loaded
		h := f.mustLoad(t)

		// Then neither carries a source, so the component resolves to the project path
		if k := kustomization(h.Generate(), "k"); k == nil || k.Source != "" {
			t.Errorf("expected kustomization k without a source, got %+v", k)
		}
		components := h.GetTerraformComponents()
		if len(components) != 1 || components[0].Source != "" || components[0].FullPath != filepath.Join(f.root, "terraform", "net") {
			t.Errorf("expected one local component in the project path, got %+v", components)
		}
	})

	t.Run("ClearsTheUserSourceOfUserBlueprintComponents", func(t *testing.T) {
		// Given a user blueprint whose terraform component and kustomization name the user source
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: mine\nterraform:\n- path: cluster\n  source: user\nkustomize:\n- name: app\n  path: app\n  source: user\n")

		// When the blueprint is loaded
		h := f.mustLoad(t)

		// Then neither carries a source, so the component resolves to the project path
		if k := kustomization(h.Generate(), "app"); k == nil || k.Source != "" {
			t.Errorf("expected kustomization app without a source, got %+v", k)
		}
		components := h.GetTerraformComponents()
		if len(components) != 1 || components[0].Source != "" || components[0].FullPath != filepath.Join(f.root, "terraform", "cluster") {
			t.Errorf("expected one local component in the project path, got %+v", components)
		}
	})

	t.Run("ExposesTheUserRepositoryToExpressionsWithoutTheSecretName", func(t *testing.T) {
		// Given a user blueprint repository with a ref and a secret name, and a facet that reads it
		f := newFixture(t)
		f.project(t)
		f.write(t, "contexts/local/blueprint.yaml", blueprintHeader+"metadata:\n  name: mine\nrepository:\n  url: https://github.com/acme/repo.git\n  ref:\n    branch: develop\n    tag: v1.2.3\n    semver: ~1.2\n    name: refs/heads/develop\n    commit: abc123\n  secretName: flux-system\nsources:\n- name: template\n")
		f.facet(t, "repo", "kustomize:\n- name: k\n  path: k\n  substitutions:\n    name: ${repository.name}\n    url: ${repository.url}\n    branch: ${repository.ref.branch}\n    tag: ${repository.ref.tag}\n    semver: ${repository.ref.semver}\n    ref: ${repository.ref.name}\n    commit: ${repository.ref.commit}\n    secret: ${repository.secretName ?? 'none'}\n")

		// When the blueprint is loaded
		bp := f.mustLoad(t).Generate()

		// Then the repository values resolve and the secret name is absent
		want := map[string]string{"name": "local", "url": "https://github.com/acme/repo.git", "branch": "develop", "tag": "v1.2.3", "semver": "~1.2", "ref": "refs/heads/develop", "commit": "abc123", "secret": "none"}
		if got := kustomization(bp, "k").Substitutions; !reflect.DeepEqual(got, want) {
			t.Errorf("expected substitutions %v, got %v", want, got)
		}
	})
}
