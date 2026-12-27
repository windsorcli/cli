package blueprint_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/internal/werror"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Test Setup
// =============================================================================

// setupTraceCollector creates a DefaultTraceCollector pre-loaded with contributions and config
// blocks, then finalized with the given blueprint, scope, and template root.
func setupTraceCollector(t *testing.T, bp *blueprintv1alpha1.Blueprint, scope map[string]any, contributions map[string][]blueprint.TraceContribution, configBlocks map[string][]blueprint.ConfigBlockRecord) *blueprint.DefaultTraceCollector {
	t.Helper()
	c := blueprint.NewTraceCollector()
	for path, tcs := range contributions {
		for _, tc := range tcs {
			c.RecordContribution(path, tc)
		}
	}
	for path, records := range configBlocks {
		for _, rec := range records {
			c.RecordConfigBlock(path, rec)
		}
	}
	c.Finalize(bp, scope, "")
	return c
}

// setupExplainHandler creates a BaseBlueprintHandler with a pre-loaded trace collector.
func setupExplainHandler(t *testing.T, bp *blueprintv1alpha1.Blueprint, scope map[string]any, contributions map[string][]blueprint.TraceContribution, configBlocks map[string][]blueprint.ConfigBlockRecord) *blueprint.BaseBlueprintHandler {
	t.Helper()
	h := newExplainHandler(bp)
	h.SetTraceCollector(setupTraceCollector(t, bp, scope, contributions, configBlocks))
	return h
}

// newExplainHandler creates a BaseBlueprintHandler whose composed blueprint is bp.
func newExplainHandler(bp *blueprintv1alpha1.Blueprint) *blueprint.BaseBlueprintHandler {
	rt := &runtime.Runtime{Shims: runtime.NewShims(), Evaluator: evaluator.NewMockExpressionEvaluator()}
	h := blueprint.NewBlueprintHandler(rt, artifact.NewMockArtifact())
	h.SetComposedBlueprint(bp)
	return h
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestParseExplainPath(t *testing.T) {
	t.Run("ParsesTerraformInputPath", func(t *testing.T) {
		path := "terraform.cluster.inputs.cluster_endpoint"

		p, err := blueprint.ParseExplainPath(path)

		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.Kind != blueprint.ExplainPathKindTerraformInput {
			t.Errorf("expected kind %d, got %d", blueprint.ExplainPathKindTerraformInput, p.Kind)
		}
		if p.Segment != "cluster" {
			t.Errorf("expected segment %q, got %q", "cluster", p.Segment)
		}
		if p.Key != "cluster_endpoint" {
			t.Errorf("expected key %q, got %q", "cluster_endpoint", p.Key)
		}
	})

	t.Run("ParsesKustomizeSubstitutionPath", func(t *testing.T) {
		path := "kustomize.monitoring.substitutions.cluster_domain"

		p, err := blueprint.ParseExplainPath(path)

		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.Kind != blueprint.ExplainPathKindKustomizeSubstitution {
			t.Errorf("expected kind %d, got %d", blueprint.ExplainPathKindKustomizeSubstitution, p.Kind)
		}
		if p.Segment != "monitoring" {
			t.Errorf("expected segment %q, got %q", "monitoring", p.Segment)
		}
		if p.Key != "cluster_domain" {
			t.Errorf("expected key %q, got %q", "cluster_domain", p.Key)
		}
	})

	t.Run("ParsesKustomizeComponentsPath", func(t *testing.T) {
		path := "kustomize.monitoring.components"

		p, err := blueprint.ParseExplainPath(path)

		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.Kind != blueprint.ExplainPathKindKustomizeComponents {
			t.Errorf("expected kind %d, got %d", blueprint.ExplainPathKindKustomizeComponents, p.Kind)
		}
		if p.Segment != "monitoring" {
			t.Errorf("expected segment %q, got %q", "monitoring", p.Segment)
		}
		if p.Key != "" {
			t.Errorf("expected empty key, got %q", p.Key)
		}
	})

	t.Run("ParsesConfigMapPath", func(t *testing.T) {
		path := "configMaps.values-common.CONTEXT"

		p, err := blueprint.ParseExplainPath(path)

		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.Kind != blueprint.ExplainPathKindConfigMap {
			t.Errorf("expected kind %d, got %d", blueprint.ExplainPathKindConfigMap, p.Kind)
		}
		if p.Segment != "values-common" {
			t.Errorf("expected segment %q, got %q", "values-common", p.Segment)
		}
		if p.Key != "CONTEXT" {
			t.Errorf("expected key %q, got %q", "CONTEXT", p.Key)
		}
	})

	t.Run("ReturnsErrorForEmptyPath", func(t *testing.T) {
		path := ""

		_, err := blueprint.ParseExplainPath(path)

		if err == nil {
			t.Fatal("expected error for empty path")
		}
	})

	t.Run("ReturnsErrorForMalformedPath", func(t *testing.T) {
		path := "terraform.cluster"

		_, err := blueprint.ParseExplainPath(path)

		if err == nil {
			t.Fatal("expected error for malformed path")
		}
		if werr := werror.Find(err); werr == nil || !strings.Contains(werr.Remediation, "terraform.<componentID>.inputs.<key>") {
			t.Errorf("Expected remediation containing %q, got %v", "terraform.<componentID>.inputs.<key>", werr)
		}
	})

	t.Run("ReturnsErrorForUnknownPrefix", func(t *testing.T) {
		path := "unknown.foo.bar"

		_, err := blueprint.ParseExplainPath(path)

		if err == nil {
			t.Fatal("expected error for unknown prefix")
		}
		if werr := werror.Find(err); werr == nil || !strings.Contains(werr.Remediation, "starts with terraform.") {
			t.Errorf("Expected remediation containing %q, got %v", "starts with terraform.", werr)
		}
	})

	t.Run("TrimsWhitespace", func(t *testing.T) {
		path := "  kustomize.monitoring.components  "

		p, err := blueprint.ParseExplainPath(path)

		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.Kind != blueprint.ExplainPathKindKustomizeComponents || p.Segment != "monitoring" {
			t.Errorf("expected kustomize components monitoring, got kind=%d segment=%q", p.Kind, p.Segment)
		}
	})

	t.Run("ReturnsErrorForInvalidTerraformPath", func(t *testing.T) {
		path := "terraform.cluster.outputs.endpoint"

		_, err := blueprint.ParseExplainPath(path)

		if err == nil {
			t.Fatal("expected error for terraform path without inputs segment")
		}
		if werr := werror.Find(err); werr == nil || !strings.Contains(werr.Remediation, "terraform.<componentID>.inputs.<key>") {
			t.Errorf("Expected remediation containing %q, got %v", "terraform.<componentID>.inputs.<key>", werr)
		}
	})

	t.Run("ReturnsErrorForInvalidKustomizePath", func(t *testing.T) {
		path := "kustomize.monitoring.foo.bar"

		_, err := blueprint.ParseExplainPath(path)

		if err == nil {
			t.Fatal("expected error for kustomize path without substitutions or components")
		}
		if werr := werror.Find(err); werr == nil || !strings.Contains(werr.Remediation, "kustomize.<name>.components") {
			t.Errorf("Expected remediation containing %q, got %v", "kustomize.<name>.components", werr)
		}
	})

	cases := []struct {
		path string
		want blueprint.ExplainPath
	}{
		{"terraform.net.inputs.cidr", blueprint.ExplainPath{Kind: blueprint.ExplainPathKindTerraformInput, Segment: "net", Key: "cidr"}},
		{"kustomize.k.substitutions.a.b", blueprint.ExplainPath{Kind: blueprint.ExplainPathKindKustomizeSubstitution, Segment: "k", Key: "a.b"}},
		{"kustomize.k.components", blueprint.ExplainPath{Kind: blueprint.ExplainPathKindKustomizeComponents, Segment: "k"}},
		{"configMaps.values-common.domain", blueprint.ExplainPath{Kind: blueprint.ExplainPathKindConfigMap, Segment: "values-common", Key: "domain"}},
		{"substitutions.domain", blueprint.ExplainPath{Kind: blueprint.ExplainPathKindSubstitution, Key: "domain"}},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			got, err := blueprint.ParseExplainPath(c.path)
			if err != nil || got != c.want {
				t.Errorf("expected %+v, got %+v (err=%v)", c.want, got, err)
			}
			if got.String() != c.path {
				t.Errorf("expected String() to round-trip to %q, got %q", c.path, got.String())
			}
		})
	}

	for _, path := range []string{"", "terraform", "terraform.net.outputs.x", "kustomize.k.paths.x", "configMaps.only", "unknown.a.b"} {
		t.Run("Rejects"+path, func(t *testing.T) {
			if _, err := blueprint.ParseExplainPath(path); err == nil {
				t.Errorf("expected an error for %q", path)
			}
		})
	}
}

func TestExplainPath_String(t *testing.T) {
	t.Run("ReturnsTerraformInputString", func(t *testing.T) {
		p := blueprint.ExplainPath{Kind: blueprint.ExplainPathKindTerraformInput, Segment: "cluster", Key: "endpoint"}

		s := p.String()

		if s != "terraform.cluster.inputs.endpoint" {
			t.Errorf("expected %q, got %q", "terraform.cluster.inputs.endpoint", s)
		}
	})

	t.Run("ReturnsKustomizeSubstitutionString", func(t *testing.T) {
		p := blueprint.ExplainPath{Kind: blueprint.ExplainPathKindKustomizeSubstitution, Segment: "monitoring", Key: "domain"}

		s := p.String()

		if s != "kustomize.monitoring.substitutions.domain" {
			t.Errorf("expected %q, got %q", "kustomize.monitoring.substitutions.domain", s)
		}
	})

	t.Run("ReturnsKustomizeComponentsString", func(t *testing.T) {
		p := blueprint.ExplainPath{Kind: blueprint.ExplainPathKindKustomizeComponents, Segment: "monitoring"}

		s := p.String()

		if s != "kustomize.monitoring.components" {
			t.Errorf("expected %q, got %q", "kustomize.monitoring.components", s)
		}
	})

	t.Run("ReturnsConfigMapString", func(t *testing.T) {
		p := blueprint.ExplainPath{Kind: blueprint.ExplainPathKindConfigMap, Segment: "values-common", Key: "CONTEXT"}

		s := p.String()

		if s != "configMaps.values-common.CONTEXT" {
			t.Errorf("expected %q, got %q", "configMaps.values-common.CONTEXT", s)
		}
	})

	t.Run("ReturnsEmptyStringForUnknownKind", func(t *testing.T) {
		p := blueprint.ExplainPath{Kind: blueprint.ExplainPathKind(99), Segment: "x", Key: "y"}

		s := p.String()

		if s != "" {
			t.Errorf("expected empty string, got %q", s)
		}
	})
}

func TestExplainTrace_MarshalJSON(t *testing.T) {
	t.Run("WritesEveryFieldOfTheTrace", func(t *testing.T) {
		// Given a trace with a contribution that has nested reads
		trace := &blueprint.ExplainTrace{
			Path:     "terraform.x.inputs.y",
			Value:    "v",
			Deferred: true,
			Contributions: []blueprint.ExplainContribution{{
				SourceName:   "template",
				FacetPath:    filepath.Join("facets", "a.yaml"),
				AbsFacetPath: filepath.Join("project", "facets", "a.yaml"),
				Line:         4,
				Ordinal:      100,
				Strategy:     "merge",
				Expression:   "${a.b}",
				Effective:    true,
				ScopeRefs: []blueprint.ExplainScopeRef{{
					Name:      "a.b",
					Source:    filepath.Join("project", "facets", "b.yaml"),
					FacetPath: filepath.Join("facets", "b.yaml"),
					Line:      9,
					Nested:    []blueprint.ExplainScopeRef{{Name: "c", Status: "not set"}},
				}},
			}},
		}

		// When the trace is marshaled
		got, err := json.Marshal(trace)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the JSON has every contract field and only the relative facet paths
		want := `{"path":"terraform.x.inputs.y","value":"v","deferred":true,"contributions":[` +
			`{"source":"template","facet":"facets/a.yaml","line":4,"expression":"${a.b}","effective":true,"strategy":"merge","reads":[` +
			`{"name":"a.b","status":"resolved","facet":"facets/b.yaml","line":9,"reads":[` +
			`{"name":"c","status":"not set","facet":"","line":0,"reads":[]}]}]}]}`
		if string(got) != want {
			t.Errorf("Expected %s, got %s", want, got)
		}
	})

	t.Run("WritesEmptyContributionsAsList", func(t *testing.T) {
		// Given a trace with no contributions
		trace := blueprint.ExplainTrace{Path: "substitutions.x"}

		// When the trace is marshaled
		got, err := json.Marshal(trace)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then contributions is an empty list
		want := `{"path":"substitutions.x","value":"","deferred":false,"contributions":[]}`
		if string(got) != want {
			t.Errorf("Expected %s, got %s", want, got)
		}
	})
}

func TestExplain(t *testing.T) {
	t.Run("ResolvesLiteralTerraformInput", func(t *testing.T) {
		// Given a trace collector with a literal terraform input contribution
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "networking", Inputs: map[string]any{"domain_name": "example.com"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.networking.inputs.domain_name": {{
				FacetPath:  "/tmp/facets/base.yaml",
				SourceName: "template",
				Ordinal:    100,
				Strategy:   "merge",
				RawValue:   "example.com",
			}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the terraform input path
		trace, err := h.Explain("terraform.networking.inputs.domain_name")

		// Then the trace should resolve the literal value
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "example.com" {
			t.Errorf("expected value %q, got %q", "example.com", trace.Value)
		}
		if len(trace.Contributions) == 0 {
			t.Fatal("expected at least one contribution")
		}
		if trace.Contributions[0].SourceName != "template" {
			t.Errorf("expected source %q, got %q", "template", trace.Contributions[0].SourceName)
		}
	})

	t.Run("ReturnsNotFoundForAnUnknownFluxTier", func(t *testing.T) {
		// Given a blueprint with a flux system
		bp := &blueprintv1alpha1.Blueprint{
			FluxSystems: []blueprintv1alpha1.FluxSystem{{Name: "demo", Install: &blueprintv1alpha1.Kustomization{}}},
		}
		h := setupExplainHandler(t, bp, nil, nil, nil)

		// When explaining a tier that the system does not compile
		_, err := h.Explain("kustomize.demo-resources-missing.substitutions.color")

		// Then the error names the tier
		if err == nil || !strings.Contains(err.Error(), `kustomization "demo-resources-missing" not found`) {
			t.Errorf("Expected a not found error, got %v", err)
		}
	})

	t.Run("ResolvesExpressionTerraformInput", func(t *testing.T) {
		// Given a trace collector with an expression-derived input
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "networking", Inputs: map[string]any{"cidr_block": "10.0.0.0/16"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.networking.inputs.cidr_block": {{
				FacetPath:  "/tmp/facets/base.yaml",
				SourceName: "template",
				Ordinal:    100,
				Strategy:   "merge",
				RawValue:   "${network.cidr_block}",
			}},
		}
		scope := map[string]any{
			"network": map[string]any{"cidr_block": "10.0.0.0/16"},
		}
		h := setupExplainHandler(t, bp, scope, contribs, nil)

		// When explaining the expression input
		trace, err := h.Explain("terraform.networking.inputs.cidr_block")

		// Then the trace should include the expression
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "10.0.0.0/16" {
			t.Errorf("expected value %q, got %q", "10.0.0.0/16", trace.Value)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		if effective.Expression != "${network.cidr_block}" {
			t.Errorf("expected expression %q, got %q", "${network.cidr_block}", effective.Expression)
		}
	})

	t.Run("ResolvesDeferredTerraformInput", func(t *testing.T) {
		// Given a trace collector with a deferred expression
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "cluster", Inputs: map[string]any{"endpoint": "${cluster.endpoint ?? fallback.endpoint}"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.cluster.inputs.endpoint": {{
				FacetPath:  "/tmp/facets/provider.yaml",
				SourceName: "template",
				Ordinal:    200,
				Strategy:   "merge",
				RawValue:   "${cluster.endpoint ?? fallback.endpoint}",
			}},
		}
		configBlocks := map[string][]blueprint.ConfigBlockRecord{
			"config.fallback.endpoint": {{
				FacetPath: "/tmp/facets/provider.yaml",
				Line:      12,
			}},
		}
		scope := map[string]any{
			"fallback": map[string]any{"endpoint": "${terraform_output(\"compute\")}"},
		}
		h := setupExplainHandler(t, bp, scope, contribs, configBlocks)

		// When explaining the deferred input
		trace, err := h.Explain("terraform.cluster.inputs.endpoint")

		// Then the value should contain the unresolved expression
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "${cluster.endpoint ?? fallback.endpoint}" {
			t.Errorf("expected deferred expression as value, got %q", trace.Value)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		hasDeferredRef := false
		for _, ref := range effective.ScopeRefs {
			if ref.Name == "fallback.endpoint" && ref.Status == "deferred" {
				hasDeferredRef = true
			}
		}
		if !hasDeferredRef {
			t.Error("expected a deferred scope ref for fallback.endpoint")
		}
	})

	t.Run("ResolvesExpressionWithTernary", func(t *testing.T) {
		// Given an expression using a ternary conditional
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"out": "yes"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.out": {{
				FacetPath: "/tmp/f.yaml",
				RawValue:  "${addons.enabled ? 'yes' : 'no'}",
			}},
		}
		scope := map[string]any{"addons": map[string]any{"enabled": true}}
		h := setupExplainHandler(t, bp, scope, contribs, nil)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.out")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "yes" {
			t.Errorf("expected value %q, got %q", "yes", trace.Value)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var found bool
		for _, ref := range effective.ScopeRefs {
			if ref.Name == "addons.enabled" {
				found = true
				break
			}
		}
		// Then the trace should resolve and include the scope ref from the ternary
		if !found {
			t.Error("expected scope ref addons.enabled from ternary expression")
		}
	})

	t.Run("ResolvesExpressionWithRefInCallArg", func(t *testing.T) {
		// Given an expression with a function call whose argument is a scope ref
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"out": "10.0.0.1"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.out": {{
				FacetPath: "/tmp/f.yaml",
				RawValue:  "${env(network.ip)}",
			}},
		}
		scope := map[string]any{"network": map[string]any{"ip": "IP_ADDR"}}
		h := setupExplainHandler(t, bp, scope, contribs, nil)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.out")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var found bool
		for _, ref := range effective.ScopeRefs {
			if ref.Name == "network.ip" {
				found = true
				break
			}
		}
		// Then the trace should include the scope ref from the call argument
		if !found {
			t.Error("expected scope ref network.ip from call argument")
		}
	})

	t.Run("ResolvesExpressionWithLet", func(t *testing.T) {
		// Given an expression using let that references config
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"out": "resolved"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.out": {{
				FacetPath: "/tmp/f.yaml",
				RawValue:  "${let x = config.base; x}",
			}},
		}
		scope := map[string]any{"config": map[string]any{"base": "resolved"}}
		h := setupExplainHandler(t, bp, scope, contribs, nil)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.out")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var found bool
		for _, ref := range effective.ScopeRefs {
			if ref.Name == "config.base" {
				found = true
				break
			}
		}
		// Then the trace should include the scope ref from the let expression
		if !found {
			t.Error("expected scope ref config.base from let expression")
		}
	})

	t.Run("ResolvesExpressionWithScopeRefToMap", func(t *testing.T) {
		// Given an expression that references a scope ref resolving to a map
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"config": "${refs.block}"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.config": {{FacetPath: "/tmp/f.yaml", RawValue: "${refs.block}"}},
		}
		scope := map[string]any{
			"refs": map[string]any{"block": map[string]any{"key": "val"}},
		}
		h := setupExplainHandler(t, bp, scope, contribs, nil)

		// When explaining the input (value is resolved from scope map)
		trace, err := h.Explain("terraform.x.inputs.config")

		// Then the trace should be produced without error and value should be present
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "map[key:val]" && trace.Value != "{\"key\":\"val\"}" {
			if trace.Value == "" {
				t.Error("expected non-empty value")
			}
		}
	})

	t.Run("ExpandScopeRefNotSet", func(t *testing.T) {
		// Given an expression referencing a path whose root is in scope but path is not set
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"out": ""}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.out": {{FacetPath: "/tmp/f.yaml", RawValue: "${missing.nested}"}},
		}
		scope := map[string]any{"missing": map[string]any{}}
		h := setupExplainHandler(t, bp, scope, contribs, nil)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.out")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var ref *blueprint.ExplainScopeRef
		for i := range effective.ScopeRefs {
			if effective.ScopeRefs[i].Name == "missing.nested" {
				ref = &effective.ScopeRefs[i]
				break
			}
		}
		// Then the scope ref should have status "not set"
		if ref == nil {
			t.Fatal("expected scope ref missing.nested")
		}
		if ref.Status != "not set" {
			t.Errorf("expected status %q, got %q", "not set", ref.Status)
		}
	})

	t.Run("ExpandScopeRefCycle", func(t *testing.T) {
		// Given an expression where a ref's raw value references itself (cycle)
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"out": "val"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.out": {{FacetPath: "/tmp/f.yaml", RawValue: "${self}"}},
		}
		configBlocks := map[string][]blueprint.ConfigBlockRecord{
			"config.self": {{FacetPath: "/tmp/f.yaml", RawValue: "${self}"}},
		}
		scope := map[string]any{"self": "val"}
		h := setupExplainHandler(t, bp, scope, contribs, configBlocks)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.out")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var selfRef *blueprint.ExplainScopeRef
		for i := range effective.ScopeRefs {
			if effective.ScopeRefs[i].Name == "self" {
				selfRef = &effective.ScopeRefs[i]
				break
			}
		}
		if selfRef == nil {
			t.Fatal("expected scope ref self")
		}
		var cycleInNested bool
		for _, n := range selfRef.Nested {
			if n.Name == "self" && n.Status == "cycle" {
				cycleInNested = true
				break
			}
		}
		// Then the nested ref should show status cycle
		if !cycleInNested {
			t.Error("expected nested ref self with status cycle")
		}
	})

	t.Run("ExpandScopeRefMapWithNestedExpr", func(t *testing.T) {
		// Given an expression referencing a ref whose raw value is a map containing nested expressions
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"out": "resolved"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.out": {{FacetPath: "/tmp/f.yaml", RawValue: "${refs.block}"}},
		}
		configBlocks := map[string][]blueprint.ConfigBlockRecord{
			"config.refs.block": {{FacetPath: "/tmp/f.yaml", RawValue: map[string]any{"inner": "${other.ref}"}}},
		}
		scope := map[string]any{
			"refs":  map[string]any{"block": map[string]any{"inner": "resolved"}},
			"other": map[string]any{"ref": "resolved"},
		}
		h := setupExplainHandler(t, bp, scope, contribs, configBlocks)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.out")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var blockRef *blueprint.ExplainScopeRef
		for i := range effective.ScopeRefs {
			if effective.ScopeRefs[i].Name == "refs.block" {
				blockRef = &effective.ScopeRefs[i]
				break
			}
		}
		if blockRef == nil {
			t.Fatal("expected scope ref refs.block")
		}
		var found bool
		for _, n := range blockRef.Nested {
			if n.Name == "refs.block.inner" {
				found = true
				break
			}
		}
		// Then the nested ref should be expanded from the map-with-expr
		if !found {
			t.Error("expected nested ref refs.block.inner from map-with-expr expansion")
		}
	})

	t.Run("ExpandTopLevelConfigBlockMapWithNestedExpr", func(t *testing.T) {
		// Given an expression referencing a top-level config block (no dot) whose raw value
		// is a map containing nested expressions
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"patches": "resolved"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.patches": {{FacetPath: "/tmp/f.yaml", RawValue: "${mypatch}"}},
		}
		configBlocks := map[string][]blueprint.ConfigBlockRecord{
			"config.mypatch": {{
				FacetPath: "/tmp/f.yaml",
				RawValue: map[string]any{
					"machine": map[string]any{
						"network": "${net.driver}",
					},
					"cluster": map[string]any{
						"sans": "${cert.list}",
					},
				},
			}},
		}
		scope := map[string]any{
			"mypatch": map[string]any{
				"machine": map[string]any{"network": "resolved"},
				"cluster": map[string]any{"sans": "resolved"},
			},
			"net":  map[string]any{"driver": "bridge"},
			"cert": map[string]any{"list": "san1,san2"},
		}
		h := setupExplainHandler(t, bp, scope, contribs, configBlocks)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.patches")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var patchRef *blueprint.ExplainScopeRef
		for i := range effective.ScopeRefs {
			if effective.ScopeRefs[i].Name == "mypatch" {
				patchRef = &effective.ScopeRefs[i]
				break
			}
		}
		if patchRef == nil {
			t.Fatal("expected scope ref mypatch")
		}
		nestedNames := make(map[string]bool)
		for _, n := range patchRef.Nested {
			nestedNames[n.Name] = true
		}

		// Then the top-level map config block should expand nested expression paths
		if !nestedNames["mypatch.machine.network"] {
			t.Error("expected nested ref mypatch.machine.network")
		}
		if !nestedNames["mypatch.cluster.sans"] {
			t.Error("expected nested ref mypatch.cluster.sans")
		}
	})

	t.Run("ExpandScopeRefNilValue", func(t *testing.T) {
		// Given a ref that is in scope but value is nil and no config block
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"out": ""}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.out": {{FacetPath: "/tmp/f.yaml", RawValue: "${nilkey}"}},
		}
		scope := map[string]any{"nilkey": nil}
		h := setupExplainHandler(t, bp, scope, contribs, nil)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.out")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var found bool
		for _, ref := range effective.ScopeRefs {
			if ref.Name == "nilkey" {
				found = true
				break
			}
		}
		// Then the scope ref should still be present
		if !found {
			t.Error("expected scope ref nilkey")
		}
	})

	t.Run("ResolvesKustomizeSubstitution", func(t *testing.T) {
		// Given a trace collector with a kustomize substitution contribution
		bp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "monitoring", Substitutions: map[string]string{"domain": "test.example.com"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"kustomize.monitoring.substitutions.domain": {{
				FacetPath:  "/tmp/facets/base.yaml",
				SourceName: "template",
				Ordinal:    100,
				Strategy:   "merge",
				RawValue:   "${dns.domain}",
			}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the substitution
		trace, err := h.Explain("kustomize.monitoring.substitutions.domain")

		// Then the trace should resolve the substitution value
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "test.example.com" {
			t.Errorf("expected value %q, got %q", "test.example.com", trace.Value)
		}
	})

	t.Run("ResolvesKustomizeComponents", func(t *testing.T) {
		// Given a trace collector with kustomize components contributions
		bp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "monitoring", Components: []string{"prometheus", "grafana"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"kustomize.monitoring.components": {{
				FacetPath:     "/tmp/facets/base.yaml",
				SourceName:    "template",
				Ordinal:       100,
				Strategy:      "merge",
				RawComponents: []string{"prometheus", "grafana"},
			}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the components list
		trace, err := h.Explain("kustomize.monitoring.components")

		// Then the trace should list each component as a contribution
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(trace.Contributions) != 2 {
			t.Fatalf("expected 2 contributions, got %d", len(trace.Contributions))
		}
		if trace.Contributions[0].Expression != "prometheus" {
			t.Errorf("expected first component %q, got %q", "prometheus", trace.Contributions[0].Expression)
		}
		if trace.Contributions[1].Expression != "grafana" {
			t.Errorf("expected second component %q, got %q", "grafana", trace.Contributions[1].Expression)
		}
	})

	t.Run("ExplainResolvesLineFromRealFacetFileForComponents", func(t *testing.T) {
		// Given a real facet YAML file on disk with kustomize components
		dir := t.TempDir()
		facetPath := filepath.Join(dir, "facet.yaml")
		facetYAML := `kustomize:
  - name: monitoring
    path: monitoring
    components:
      - prometheus
      - grafana
`
		if err := os.WriteFile(facetPath, []byte(facetYAML), 0644); err != nil {
			t.Fatalf("write facet: %v", err)
		}
		bp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "monitoring", Components: []string{"prometheus", "grafana"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"kustomize.monitoring.components": {{
				FacetPath:     facetPath,
				SourceName:    "template",
				RawComponents: []string{"prometheus", "grafana"},
			}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the components path
		trace, err := h.Explain("kustomize.monitoring.components")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// Then each contribution should have a non-zero line from the facet file
		if len(trace.Contributions) != 2 {
			t.Fatalf("expected 2 contributions, got %d", len(trace.Contributions))
		}
		if trace.Contributions[0].Line == 0 {
			t.Error("expected non-zero line from real facet file for prometheus")
		}
		if trace.Contributions[1].Line == 0 {
			t.Error("expected non-zero line from real facet file for grafana")
		}
	})

	t.Run("ExplainResolvesLineFromRealFacetFileForTerraformInput", func(t *testing.T) {
		// Given a real facet YAML file with terraform/inputs
		dir := t.TempDir()
		facetPath := filepath.Join(dir, "facet.yaml")
		facetYAML := `terraform:
  - name: cluster
    inputs:
      domain_name: example.com
`
		if err := os.WriteFile(facetPath, []byte(facetYAML), 0644); err != nil {
			t.Fatalf("write facet: %v", err)
		}
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "cluster", Inputs: map[string]any{"domain_name": "example.com"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.cluster.inputs.domain_name": {{
				FacetPath:  facetPath,
				SourceName: "template",
				RawValue:   "example.com",
				Line:       4,
			}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the terraform input path
		trace, err := h.Explain("terraform.cluster.inputs.domain_name")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// Then the contribution should have a non-zero line from the facet file
		if len(trace.Contributions) == 0 {
			t.Fatal("expected at least one contribution")
		}
		if trace.Contributions[0].Line == 0 {
			t.Error("expected non-zero line from real facet file for domain_name key")
		}
	})

	t.Run("ExplainResolvesNestedConfigKeyLineFromRealFacetFile", func(t *testing.T) {
		// Given a real facet with config block and nested value map, and config block for the parent key
		dir := t.TempDir()
		facetPath := filepath.Join(dir, "facet.yaml")
		facetYAML := `config:
  - name: cluster
    value:
      nested:
        value: val
`
		if err := os.WriteFile(facetPath, []byte(facetYAML), 0644); err != nil {
			t.Fatalf("write facet: %v", err)
		}
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"domain": "${cluster.nested.value}"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.domain": {{
				FacetPath:  facetPath,
				SourceName: "template",
				RawValue:   "${cluster.nested.value}",
			}},
		}
		configBlocks := map[string][]blueprint.ConfigBlockRecord{
			"config.cluster.nested": {{
				FacetPath: facetPath,
				Line:      1,
				RawValue:  map[string]any{"value": "val"},
			}},
		}
		scope := map[string]any{
			"cluster": map[string]any{
				"nested": map[string]any{"value": "val"},
			},
		}
		h := setupExplainHandler(t, bp, scope, contribs, configBlocks)

		// When explaining the input
		trace, err := h.Explain("terraform.x.inputs.domain")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var scopeRef *blueprint.ExplainScopeRef
		for i := range effective.ScopeRefs {
			if effective.ScopeRefs[i].Name == "cluster.nested.value" {
				scopeRef = &effective.ScopeRefs[i]
				break
			}
		}
		// Then the scope ref should have a non-zero line from the nested key
		if scopeRef == nil {
			t.Fatal("expected scope ref cluster.nested.value")
		}
		if scopeRef.Line == 0 {
			t.Error("expected non-zero Line from resolveNestedConfigLine with real facet (astMapKeyLine)")
		}
	})

	t.Run("ExplainResolvesComponentLineWhenEntryMatchesExpressionPathPrefix", func(t *testing.T) {
		// Given a real facet with components list containing an expression with path-prefix literal
		dir := t.TempDir()
		facetPath := filepath.Join(dir, "facet.yaml")
		facetYAML := `kustomize:
  - name: monitoring
    path: monitoring
    components:
      - ${'base/' + base}
`
		if err := os.WriteFile(facetPath, []byte(facetYAML), 0644); err != nil {
			t.Fatalf("write facet: %v", err)
		}
		bp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "monitoring", Components: []string{"base/prometheus"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"kustomize.monitoring.components": {{
				FacetPath:     facetPath,
				SourceName:    "template",
				RawComponents: []string{"${'base/' + base}"},
			}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the components path
		trace, err := h.Explain("kustomize.monitoring.components")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// Then the contribution should have a non-zero line from the expression match
		if len(trace.Contributions) != 1 {
			t.Fatalf("expected 1 contribution, got %d", len(trace.Contributions))
		}
		if trace.Contributions[0].Line == 0 {
			t.Error("expected non-zero line from expression path-prefix match (astSeqEntryMatch expression branch)")
		}
	})

	t.Run("ResolvesConfigMapValue", func(t *testing.T) {
		// Given a handler with a composed blueprint containing a configMap
		bp := &blueprintv1alpha1.Blueprint{
			ConfigMaps: map[string]map[string]string{
				"values-common": {"CONTEXT": "default"},
			},
		}
		h := setupExplainHandler(t, bp, nil, nil, nil)

		// When explaining the configMap value
		trace, err := h.Explain("configMaps.values-common.CONTEXT")

		// Then the trace should resolve the configMap value
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "default" {
			t.Errorf("expected value %q, got %q", "default", trace.Value)
		}
		if len(trace.Contributions) == 0 {
			t.Fatal("expected at least one contribution")
		}
		if trace.Contributions[0].SourceName != "composition (runtime config)" {
			t.Errorf("expected source %q, got %q", "composition (runtime config)", trace.Contributions[0].SourceName)
		}
	})

	t.Run("ReturnsErrorForMissingComponent", func(t *testing.T) {
		// Given a handler with an empty composed blueprint
		bp := &blueprintv1alpha1.Blueprint{}
		h := setupExplainHandler(t, bp, nil, nil, nil)

		// When explaining a nonexistent terraform component
		_, err := h.Explain("terraform.nonexistent.inputs.foo")

		// Then an error should be returned
		if err == nil {
			t.Fatal("expected error for missing component")
		}
	})

	t.Run("ReturnsErrorWhenBlueprintNotComposed", func(t *testing.T) {
		// Given a handler with no composed blueprint
		h := setupExplainHandler(t, nil, nil, nil, nil)

		// When explaining any path
		_, err := h.Explain("terraform.cluster.inputs.endpoint")

		// Then an error should be returned
		if err == nil {
			t.Fatal("expected error when blueprint not composed")
		}
	})

	t.Run("MarksEffectiveContributor", func(t *testing.T) {
		// Given a trace collector with two contributions where the second replaces the first
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "networking", Inputs: map[string]any{"domain_name": "override.com"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.networking.inputs.domain_name": {
				{
					FacetPath:  "/tmp/facets/base.yaml",
					SourceName: "template",
					Ordinal:    100,
					Strategy:   "merge",
					RawValue:   "base.com",
				},
				{
					FacetPath:  "/tmp/facets/override.yaml",
					SourceName: "template",
					Ordinal:    200,
					Strategy:   "replace",
					RawValue:   "override.com",
				},
			},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the input
		trace, err := h.Explain("terraform.networking.inputs.domain_name")

		// Then the replace contribution should be marked effective
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(trace.Contributions) != 2 {
			t.Fatalf("expected 2 contributions, got %d", len(trace.Contributions))
		}
		if trace.Contributions[0].Effective {
			t.Error("first contribution (lower ordinal merge) should not be effective")
		}
		if !trace.Contributions[1].Effective {
			t.Error("second contribution (higher ordinal replace) should be effective")
		}
	})

	t.Run("ResolvesTerraformInputWithNestedKey", func(t *testing.T) {
		// Given a trace collector with a terraform input using a dotted key path
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"nested": map[string]any{"deep": map[string]any{"key": "val"}}}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.nested.deep.key": {{FacetPath: "/tmp/f.yaml", RawValue: "val"}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the nested key path
		trace, err := h.Explain("terraform.x.inputs.nested.deep.key")

		// Then the trace should resolve the nested value
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "val" {
			t.Errorf("expected value %q, got %q", "val", trace.Value)
		}
	})

	t.Run("ResolvesTerraformInputWithMapValue", func(t *testing.T) {
		// Given a trace collector with a terraform input whose value is a map
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"tags": map[string]any{"env": "test", "role": "web"}}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.tags": {{FacetPath: "/tmp/f.yaml", RawValue: map[string]any{"env": "test"}}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the map input
		trace, err := h.Explain("terraform.x.inputs.tags")

		// Then the trace should format the map as JSON
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value == "" {
			t.Error("expected non-empty value for map input")
		}
	})

	t.Run("KeepsLongMapValueComplete", func(t *testing.T) {
		// Given a map input that is longer than one line of output
		long := strings.Repeat("x", 200)
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"tags": map[string]any{"env": long}}},
			},
		}
		h := setupExplainHandler(t, bp, nil, nil, nil)

		// When explaining the map input
		trace, err := h.Explain("terraform.x.inputs.tags")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Then the value is the complete JSON
		if want := `{"env":"` + long + `"}`; trace.Value != want {
			t.Errorf("expected %q, got %q", want, trace.Value)
		}
	})

	t.Run("ResolvesKustomizeComponentsWithExpressionDerivedEntry", func(t *testing.T) {
		// Given a trace collector where a resolved component came from an expression
		bp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "lb", Components: []string{"fluentd"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"kustomize.lb.components": {{
				FacetPath:     "/tmp/f.yaml",
				SourceName:    "template",
				RawComponents: []string{"${'fluentd'}"},
			}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the components list
		trace, err := h.Explain("kustomize.lb.components")

		// Then the entry should be attributed to the facet with the expression
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(trace.Contributions) != 1 {
			t.Fatalf("expected 1 contribution, got %d", len(trace.Contributions))
		}
		if trace.Contributions[0].SourceName != "template" {
			t.Errorf("expected source %q, got %q", "template", trace.Contributions[0].SourceName)
		}
		if trace.Contributions[0].Expression != "fluentd" {
			t.Errorf("expected expression %q, got %q", "fluentd", trace.Contributions[0].Expression)
		}
	})

	t.Run("ResolvesKustomizeComponentsWithUnmatchedEntry", func(t *testing.T) {
		// Given a trace collector where one resolved component has no matching contribution
		bp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "lb", Components: []string{"prometheus", "unknown-component"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"kustomize.lb.components": {{
				FacetPath:     "/tmp/f.yaml",
				RawComponents: []string{"prometheus"},
			}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the components list
		trace, err := h.Explain("kustomize.lb.components")

		// Then the unmatched entry should show as "composed blueprint"
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(trace.Contributions) != 2 {
			t.Fatalf("expected 2 contributions, got %d", len(trace.Contributions))
		}
		var composed *blueprint.ExplainContribution
		for i := range trace.Contributions {
			if trace.Contributions[i].SourceName == "composed blueprint" {
				composed = &trace.Contributions[i]
				break
			}
		}
		if composed == nil {
			t.Fatal("expected one contribution with source \"composed blueprint\"")
		}
		if composed.Expression != "unknown-component" {
			t.Errorf("expected expression %q, got %q", "unknown-component", composed.Expression)
		}
	})

	t.Run("ExplainWithNoTraceCollector", func(t *testing.T) {
		// Given a handler whose trace collector is not set
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"key": "val"}},
			},
		}
		h := newExplainHandler(bp)

		// When explaining the input
		_, err := h.Explain("terraform.x.inputs.key")

		// Then an error should be returned since no trace collector is set
		if err == nil {
			t.Fatal("expected error when trace collector not set")
		}
	})

	t.Run("ReturnsErrorForMissingKustomization", func(t *testing.T) {
		// Given a handler with a blueprint that has no kustomizations
		bp := &blueprintv1alpha1.Blueprint{}
		h := setupExplainHandler(t, bp, nil, nil, nil)

		// When explaining a nonexistent kustomization
		_, err := h.Explain("kustomize.nonexistent.components")

		// Then an error should be returned
		if err == nil {
			t.Fatal("expected error for missing kustomization")
		}
	})

	t.Run("KustomizationWithNilSubstitutions", func(t *testing.T) {
		// Given a handler with a kustomization that has nil substitutions
		bp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "monitoring", Substitutions: nil},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"kustomize.monitoring.substitutions.domain": {{FacetPath: "/tmp/f.yaml", SourceName: "template"}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining any substitution key
		trace, err := h.Explain("kustomize.monitoring.substitutions.domain")

		// Then the trace value is empty and no error
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "" {
			t.Errorf("expected empty value, got %q", trace.Value)
		}
	})

	t.Run("KustomizationSubstitutionKeyMissing", func(t *testing.T) {
		// Given a handler with a kustomization whose substitutions omit the requested key
		bp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "monitoring", Substitutions: map[string]string{"other": "val"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"kustomize.monitoring.substitutions.other": {{FacetPath: "/tmp/f.yaml", RawValue: "val"}},
		}
		h := setupExplainHandler(t, bp, nil, contribs, nil)

		// When explaining the missing substitution key
		trace, err := h.Explain("kustomize.monitoring.substitutions.missing")

		// Then the trace value is empty and no error
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if trace.Value != "" {
			t.Errorf("expected empty value, got %q", trace.Value)
		}
	})

	t.Run("ConfigMapNotFound", func(t *testing.T) {
		// Given a handler with a blueprint that has no such configMap
		bp := &blueprintv1alpha1.Blueprint{
			ConfigMaps: map[string]map[string]string{"other": {}},
		}
		h := setupExplainHandler(t, bp, nil, nil, nil)

		// When explaining a nonexistent configMap name
		_, err := h.Explain("configMaps.nonexistent.KEY")

		// Then an error should be returned
		if err == nil {
			t.Fatal("expected error for configMap not found")
		}
	})

	t.Run("ConfigMapKeyNotFound", func(t *testing.T) {
		// Given a handler with a configMap that does not contain the key
		bp := &blueprintv1alpha1.Blueprint{
			ConfigMaps: map[string]map[string]string{
				"values-common": {"OTHER": "val"},
			},
		}
		h := setupExplainHandler(t, bp, nil, nil, nil)

		// When explaining a missing key
		_, err := h.Explain("configMaps.values-common.MISSING")

		// Then an error should be returned
		if err == nil {
			t.Fatal("expected error for configMap key not found")
		}
	})

	t.Run("TerraformComponentHasNoInputs", func(t *testing.T) {
		// Given a handler with a terraform component that has nil inputs
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "cluster", Inputs: nil},
			},
		}
		h := setupExplainHandler(t, bp, nil, nil, nil)

		// When explaining an input path
		_, err := h.Explain("terraform.cluster.inputs.endpoint")

		// Then an error should be returned
		if err == nil {
			t.Fatal("expected error when component has no inputs")
		}
	})

	t.Run("ResolvesNestedConfigLineWhenScopeRefIsDeeperThanConfigBlock", func(t *testing.T) {
		// Given an expression that references a nested config path and config blocks only have the parent key
		bp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "x", Inputs: map[string]any{"domain": "val"}},
			},
		}
		contribs := map[string][]blueprint.TraceContribution{
			"terraform.x.inputs.domain": {{
				FacetPath:  "/tmp/f.yaml",
				SourceName: "template",
				RawValue:   "${cluster.nested.deep}",
			}},
		}
		configBlocks := map[string][]blueprint.ConfigBlockRecord{
			"config.cluster.nested": {{
				FacetPath: "/tmp/f.yaml",
				Line:      10,
				RawValue:  map[string]any{"deep": "val"},
			}},
		}
		scope := map[string]any{
			"cluster": map[string]any{
				"nested": map[string]any{"deep": "val"},
			},
		}
		h := setupExplainHandler(t, bp, scope, contribs, configBlocks)

		// When explaining the input (resolveScopeRefs expands the nested ref)
		trace, err := h.Explain("terraform.x.inputs.domain")

		// Then the trace should resolve and the scope ref should be present
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		effective := findEffective(trace.Contributions)
		if effective == nil {
			t.Fatal("expected an effective contribution")
		}
		var found bool
		for _, ref := range effective.ScopeRefs {
			if ref.Name == "cluster.nested.deep" {
				found = true
				break
			}
		}
		if !found {
			t.Error("expected scope ref cluster.nested.deep")
		}
	})

	t.Run("FailsWithoutATraceCollector", func(t *testing.T) {
		// Given a loaded blueprint without a trace collector
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n  substitutions:\n    platform: ${platform}\n")
		h := f.mustLoad(t)

		// When a path is explained
		_, err := h.Explain("kustomize.k.substitutions.platform")

		// Then an error is returned
		if err == nil {
			t.Error("expected an error")
		}
	})

	t.Run("TracesAValueToTheFacetThatSetIt", func(t *testing.T) {
		// Given a blueprint loaded with a trace collector
		f := newFixture(t)
		f.project(t)
		f.facet(t, "k", "kustomize:\n- name: k\n  path: k\n  substitutions:\n    platform: ${platform}\n")
		if err := f.config.LoadConfig(); err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		h := blueprint.NewBlueprintHandler(f.runtime, f.artifact)
		h.SetTraceCollector(blueprint.NewTraceCollector())
		if err := h.LoadBlueprint(); err != nil {
			t.Fatalf("LoadBlueprint: %v", err)
		}

		// When the substitution is explained
		trace, err := h.Explain("kustomize.k.substitutions.platform")

		// Then the trace names the value, the facet, the expression, and the scope it read
		if err != nil {
			t.Fatalf("Explain: %v", err)
		}
		if trace.Value != "docker" || len(trace.Contributions) != 1 {
			t.Fatalf("unexpected trace %+v", trace)
		}
		c := trace.Contributions[0]
		if c.SourceName != "template" || c.FacetPath != filepath.Join("facets", "k.yaml") || c.Expression != "${platform}" || !c.Effective {
			t.Errorf("unexpected contribution %+v", c)
		}
		if len(c.ScopeRefs) != 1 || c.ScopeRefs[0].Name != "platform" {
			t.Errorf("expected one platform scope reference, got %+v", c.ScopeRefs)
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

func findEffective(contributions []blueprint.ExplainContribution) *blueprint.ExplainContribution {
	for i := range contributions {
		if contributions[i].Effective {
			return &contributions[i]
		}
	}
	return nil
}
