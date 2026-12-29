package provisioner_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	fluxinfra "github.com/windsorcli/cli/pkg/provisioner/flux"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/runtime/config"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProvisioner_ApplyKustomize(t *testing.T) {
	t.Run("AppliesNamedKustomization", func(t *testing.T) {
		// Given a provisioner with a kubernetes manager that applies successfully
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When ApplyKustomize is called with a valid kustomization name
		err := prov.ApplyKustomize(context.Background(), createTestBlueprint(), "test-kustomization")

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
	})

	t.Run("WaitsForOnlyTheAppliedKustomization", func(t *testing.T) {
		// Given a kubernetes manager whose readiness wait fails
		mocks := setupProvisionerMocks(t)
		var waitedFor []string
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			for _, k := range blueprint.Kustomizations {
				waitedFor = append(waitedFor, k.Name)
			}
			return fmt.Errorf("wait failed")
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When ApplyKustomize is called
		err := prov.ApplyKustomize(context.Background(), createTestBlueprint(), "test-kustomization")

		// Then the wait covers only that kustomization and its failure wraps ErrKustomizationsNotReady
		if strings.Join(waitedFor, ",") != "test-kustomization" {
			t.Errorf("Expected a wait on test-kustomization only, got %v", waitedFor)
		}
		if !errors.Is(err, provisioner.ErrKustomizationsNotReady) {
			t.Errorf("Expected a not-ready error, got %v", err)
		}
	})

	t.Run("AppliesCrdLayerByName", func(t *testing.T) {
		// Given a blueprint whose only kustomize layer is the crds: list
		mocks := setupProvisionerMocks(t)
		var applied *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = bp
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When applying the crds layer by name
		if err := prov.ApplyKustomize(context.Background(), &blueprintv1alpha1.Blueprint{Crds: []string{"cert-manager-1.16.2"}}, "crds"); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the synthesized crds kustomization is the one applied
		if applied == nil || len(applied.Kustomizations) != 1 || applied.Kustomizations[0].Name != "crds" {
			t.Errorf("expected crds kustomization applied, got %+v", applied)
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner with no blueprint
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When ApplyKustomize is called with a nil blueprint
		err := prov.ApplyKustomize(context.Background(), nil, "test-kustomization")

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for nil blueprint")
		}
		if !strings.Contains(err.Error(), "blueprint not provided") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorNilKubernetesManager", func(t *testing.T) {
		// Given a provisioner with no kubernetes manager
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)
		prov.KubernetesManager = nil

		// When ApplyKustomize is called
		err := prov.ApplyKustomize(context.Background(), createTestBlueprint(), "test-kustomization")

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for nil kubernetes manager")
		}
		if !strings.Contains(err.Error(), "kubernetes manager not configured") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorKustomizationNotFound", func(t *testing.T) {
		// Given a provisioner and a blueprint that does not contain the requested kustomization
		mocks := setupProvisionerMocks(t)
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When ApplyKustomize is called with a name not in the blueprint
		err := prov.ApplyKustomize(context.Background(), createTestBlueprint(), "nonexistent")

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for missing kustomization")
		}
		if !strings.Contains(err.Error(), "not found in blueprint") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "windsor show kustomization") {
			t.Errorf("Expected a remediation that names windsor show kustomization, got: %v", err)
		}
	})

	t.Run("ErrorDestroyOnly", func(t *testing.T) {
		// Given a blueprint whose kustomization is marked destroyOnly
		mocks := setupProvisionerMocks(t)
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		destroyOnly := true
		bp := createTestBlueprint()
		bp.Kustomizations[0].DestroyOnly = &destroyOnly

		// When ApplyKustomize is called with that kustomization name
		err := prov.ApplyKustomize(context.Background(), bp, "test-kustomization")

		// Then an error is returned indicating it cannot be applied
		if err == nil {
			t.Error("Expected error for destroyOnly kustomization")
		}
		if !strings.Contains(err.Error(), "destroy-only") {
			t.Errorf("Expected destroy-only error message, got: %v", err)
		}
	})

	t.Run("ErrorApplyBlueprintFails", func(t *testing.T) {
		// Given a provisioner whose kubernetes manager returns an error
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("apply blueprint failed")
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When ApplyKustomize is called
		err := prov.ApplyKustomize(context.Background(), createTestBlueprint(), "test-kustomization")

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for apply blueprint failure")
		}
		if !strings.Contains(err.Error(), "failed to apply kustomization") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("FiltersToSingleKustomization", func(t *testing.T) {
		// Given a provisioner and a blueprint with multiple kustomizations
		mocks := setupProvisionerMocks(t)
		var appliedBlueprint *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			appliedBlueprint = bp
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When ApplyKustomize is called with a specific kustomization name
		err := prov.ApplyKustomize(context.Background(), createTestBlueprint(), "test-kustomization")

		// Then only the named kustomization is passed to ApplyBlueprint
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
		if len(appliedBlueprint.Kustomizations) != 1 {
			t.Errorf("Expected 1 kustomization in filtered blueprint, got %d", len(appliedBlueprint.Kustomizations))
		}
		if appliedBlueprint.Kustomizations[0].Name != "test-kustomization" {
			t.Errorf("Expected kustomization name 'test-kustomization', got %q", appliedBlueprint.Kustomizations[0].Name)
		}
	})

	t.Run("PlacesNamedKustomizationSecret", func(t *testing.T) {
		// Given a blueprint whose named kustomization declares a secret referencing a configured value
		mocks := setupProvisionerMocks(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"hetzner": map[string]any{"token": "resolved-token"}}, nil
		}
		mocks.KubernetesManager.ApplyBlueprintFunc = func(*blueprintv1alpha1.Blueprint, string) error { return nil }
		mocks.KubernetesManager.GetKustomizationInventoryFunc = func(name, namespace string) ([]kubernetes.InventoryEntry, error) {
			return []kubernetes.InventoryEntry{{Kind: "Namespace", Name: "system-lb"}}, nil
		}
		var placedName, placedNs string
		mocks.KubernetesManager.ApplySecretFunc = func(name, namespace, secretType string, stringData map[string]string, owner string) error {
			placedName, placedNs = name, namespace
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		blueprint := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "lb-install", Secrets: map[string]blueprintv1alpha1.SecretEntry{
				"hcloud": {Data: map[string]string{"token": "${hetzner.token}"}},
			}},
		}}

		// When applying only that kustomization
		if err := prov.ApplyKustomize(context.Background(), blueprint, "lb-install"); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then its secret is placed into the namespace the kustomization created
		if placedName != "hcloud" || placedNs != "system-lb" {
			t.Errorf("Expected hcloud placed into system-lb, got name=%q ns=%q", placedName, placedNs)
		}
	})

	t.Run("ErrorDisabledKustomization", func(t *testing.T) {
		// Given a blueprint whose kustomization is disabled
		mocks := setupProvisionerMocks(t)
		applied := false
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = true
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		value := false
		blueprint := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "off", Enabled: &blueprintv1alpha1.BoolExpression{Value: &value}},
		}}

		// When applying it by name
		err := prov.ApplyKustomize(context.Background(), blueprint, "off")

		// Then an error reports that it is disabled and nothing is applied
		if err == nil || !strings.Contains(err.Error(), "is disabled") {
			t.Errorf("Expected a disabled error, got %v", err)
		}
		if applied {
			t.Error("Expected no apply")
		}
	})
}

func TestProvisioner_ApplyKustomizeAll(t *testing.T) {
	t.Run("AppliesAllKustomizations", func(t *testing.T) {
		// Given a provisioner with a kubernetes manager that applies successfully
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When ApplyKustomizeAll is called
		err := prov.ApplyKustomizeAll(context.Background(), createTestBlueprint())

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner with no blueprint
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When ApplyKustomizeAll is called with a nil blueprint
		err := prov.ApplyKustomizeAll(context.Background(), nil)

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for nil blueprint")
		}
		if !strings.Contains(err.Error(), "blueprint not provided") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorNilKubernetesManager", func(t *testing.T) {
		// Given a provisioner with no kubernetes manager
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)
		prov.KubernetesManager = nil

		// When ApplyKustomizeAll is called
		err := prov.ApplyKustomizeAll(context.Background(), createTestBlueprint())

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for nil kubernetes manager")
		}
		if !strings.Contains(err.Error(), "kubernetes manager not configured") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorApplyBlueprintFails", func(t *testing.T) {
		// Given a provisioner whose kubernetes manager returns an error
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("apply blueprint failed")
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When ApplyKustomizeAll is called
		err := prov.ApplyKustomizeAll(context.Background(), createTestBlueprint())

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for apply blueprint failure")
		}
		if !strings.Contains(err.Error(), "failed to apply blueprint") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})
}

func TestProvisioner_Install(t *testing.T) {
	t.Run("InstallsBlueprint", func(t *testing.T) {
		// Given a kubernetes manager that applies successfully
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			return nil
		}
		opts := &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Install is called
		blueprint := createTestBlueprint()
		err := prov.Install(context.Background(), blueprint, false)

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
	})

	t.Run("AppliesKustomizationsAsOneSectionWithAStepPerLayer", func(t *testing.T) {
		// Given a provisioner with a recording presenter
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		rec := &eventRecorder{}

		// When the blueprint resources are installed
		err := prov.Install(presenter.NewContext(context.Background(), rec), createTestBlueprint(), false)

		// Then one "Applying kustomizations" section holds a step per kustomization, and both end as applied
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if ops := rec.operations(); len(ops) != 2 || ops[0] != "Applying kustomizations" || ops[1] != "test-kustomization" {
			t.Fatalf("unexpected operations %v", ops)
		}
		if rec.events[1].ParentID != rec.events[0].ID {
			t.Errorf("expected the layer step under the section, got %+v", rec.events[1])
		}
		var applied []string
		for _, e := range rec.events {
			if e.Kind == presenter.KindApplied {
				applied = append(applied, e.Message)
			}
		}
		if strings.Join(applied, ",") != "test-kustomization,Applying kustomizations" {
			t.Errorf("expected the layer then the section to end as applied, got %v", applied)
		}
	})

	t.Run("MaterializesCrdLayerFromLocalCrdsList", func(t *testing.T) {
		// Given a blueprint whose crds: is a flat list of local references
		mocks := setupProvisionerMocks(t)
		var applied *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.ApplyBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = blueprint
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)
		blueprint := &blueprintv1alpha1.Blueprint{
			Crds:           []string{"gateway-api-experimental-1.5.1", "envoy-gateway-1.7.1"},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "cert-manager", DependsOn: []string{"crds"}}},
		}

		// When installing
		if err := prov.Install(context.Background(), blueprint, false); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then a crds layer is prepended with prune off and the caller's blueprint unchanged
		if applied == nil || len(applied.Kustomizations) != 2 {
			t.Fatalf("expected crds kustomization prepended, got %+v", applied)
		}
		crd := applied.Kustomizations[0]
		if crd.Name != "crds" || crd.Path != "crds" || crd.Source != "" {
			t.Errorf("expected name 'crds' path 'crds' source '', got name=%q path=%q source=%q", crd.Name, crd.Path, crd.Source)
		}
		if !slices.Equal(crd.Components, []string{"gateway-api-experimental-1.5.1", "envoy-gateway-1.7.1"}) {
			t.Errorf("expected components from the local crds list, got %v", crd.Components)
		}
		if crd.Prune == nil || *crd.Prune != false || crd.Wait == nil || *crd.Wait != true {
			t.Errorf("expected prune=false wait=true, got prune=%v wait=%v", crd.Prune, crd.Wait)
		}
		if len(blueprint.Kustomizations) != 1 {
			t.Errorf("expected caller blueprint untouched, got %+v", blueprint.Kustomizations)
		}
	})

	t.Run("MaterializesBackgroundLayerPerInstallSource", func(t *testing.T) {
		// Given CRDs carried by two different install sources
		mocks := setupProvisionerMocks(t)
		var applied *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.ApplyBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = blueprint
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)
		installed := true
		install := &blueprintv1alpha1.BoolExpression{Value: &installed}
		blueprint := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "core", Install: install, Crds: []string{"cert-manager-1.16.2"}},
				{Name: "acme-oci", Install: install, Crds: []string{"acme-crd-2.0.0"}},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "app", DependsOn: []string{"crds-core", "crds-acme-oci"}}},
		}

		// When installing
		if err := prov.Install(context.Background(), blueprint, false); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then each install source gets its own background layer (alphabetical), bound to its source
		if applied == nil || len(applied.Kustomizations) != 3 {
			t.Fatalf("expected two crds layers prepended, got %+v", applied)
		}
		acme, core := applied.Kustomizations[0], applied.Kustomizations[1]
		if acme.Name != "crds-acme-oci" || acme.Source != "acme-oci" {
			t.Errorf("expected crds-acme-oci bound to acme-oci, got name=%q source=%q", acme.Name, acme.Source)
		}
		if core.Name != "crds-core" || core.Source != "core" {
			t.Errorf("expected crds-core bound to core, got name=%q source=%q", core.Name, core.Source)
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When Install is called
		err := prov.Install(context.Background(), nil, false)

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for nil blueprint")
		}

		if !strings.Contains(err.Error(), "blueprint not provided") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorNilKubernetesManager", func(t *testing.T) {
		// Given a provisioner whose kubernetes manager is nil
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)
		prov.KubernetesManager = nil

		// When Install is called
		blueprint := createTestBlueprint()
		err := prov.Install(context.Background(), blueprint, false)

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for nil kubernetes manager")
		}

		if !strings.Contains(err.Error(), "kubernetes manager not configured") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorApplyBlueprint", func(t *testing.T) {
		// Given a kubernetes manager whose apply fails
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("apply blueprint failed")
		}
		opts := &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Install is called
		blueprint := createTestBlueprint()
		err := prov.Install(context.Background(), blueprint, false)

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for apply blueprint failure")
		}

		if !strings.Contains(err.Error(), "failed to apply blueprint") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ResolvesAndPlacesDeclaredSecrets", func(t *testing.T) {
		// Given a blueprint whose kustomization declares a secret referencing a configured value
		mocks := setupProvisionerMocks(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"hetzner": map[string]any{"token": "resolved-token"}}, nil
		}
		mocks.KubernetesManager.ApplyBlueprintFunc = func(*blueprintv1alpha1.Blueprint, string) error { return nil }
		mocks.KubernetesManager.GetKustomizationInventoryFunc = func(name, namespace string) ([]kubernetes.InventoryEntry, error) {
			return []kubernetes.InventoryEntry{{Kind: "Namespace", Name: "system-lb"}}, nil
		}
		var placedName, placedNs string
		var placedData map[string]string
		mocks.KubernetesManager.ApplySecretFunc = func(name, namespace, secretType string, stringData map[string]string, owner string) error {
			placedName, placedNs, placedData = name, namespace, stringData
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		blueprint := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "lb-install", Secrets: map[string]blueprintv1alpha1.SecretEntry{
				"hcloud": {Data: map[string]string{"token": "${hetzner.token}"}},
			}},
		}}

		// When installing
		if err := prov.Install(context.Background(), blueprint, false); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the resolved secret is placed into the namespace the kustomization created
		if placedName != "hcloud" || placedNs != "system-lb" || placedData["token"] != "resolved-token" {
			t.Errorf("Expected hcloud/token placed into system-lb, got name=%q ns=%q data=%v", placedName, placedNs, placedData)
		}
	})

	t.Run("FailsBeforeApplyWhenSecretResolvesEmpty", func(t *testing.T) {
		// Given a required secret reference whose configured value is empty
		mocks := setupProvisionerMocks(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"hetzner": map[string]any{"token": ""}}, nil
		}
		applied := false
		mocks.KubernetesManager.ApplyBlueprintFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			applied = true
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		blueprint := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "lb-install", Secrets: map[string]blueprintv1alpha1.SecretEntry{
				"hcloud": {Data: map[string]string{"token": "${hetzner.token}"}},
			}},
		}}

		// When installing
		err := prov.Install(context.Background(), blueprint, false)
		// Then a resolve error is returned before anything is applied
		if err == nil || !strings.Contains(err.Error(), "error resolving secrets") {
			t.Errorf("Expected resolve error, got: %v", err)
		}
		if applied {
			t.Error("Expected no apply when secret resolution fails")
		}
	})

	t.Run("FailsWhenRequiredSecretResolvesToNil", func(t *testing.T) {
		// Given a required secret whose referenced value is absent and resolves to nil
		mocks := setupProvisionerMocks(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{}, nil
		}
		mocks.KubernetesManager.ApplyBlueprintFunc = func(*blueprintv1alpha1.Blueprint, string) error { return nil }
		placed := false
		mocks.KubernetesManager.ApplySecretFunc = func(name, namespace, secretType string, stringData map[string]string, owner string) error {
			placed = true
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		blueprint := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "lb-install", Secrets: map[string]blueprintv1alpha1.SecretEntry{
				"hcloud": {Data: map[string]string{"token": "${hetzner.token}"}},
			}},
		}}

		// When installing
		// Then an error is returned and no secret is placed
		if err := prov.Install(context.Background(), blueprint, false); err == nil {
			t.Fatal("Expected error for a nil-resolving required secret, got nil")
		}
		if placed {
			t.Error("Expected no secret placed for a nil-resolving reference")
		}
	})

	t.Run("OmitsUnconfiguredOptionalSecretWithoutFailing", func(t *testing.T) {
		// Given an optional secret reference (?? default) to a value absent from configuration
		mocks := setupProvisionerMocks(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{}, nil
		}
		mocks.KubernetesManager.ApplyBlueprintFunc = func(*blueprintv1alpha1.Blueprint, string) error { return nil }
		placed := false
		mocks.KubernetesManager.ApplySecretFunc = func(name, namespace, secretType string, stringData map[string]string, owner string) error {
			placed = true
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		blueprint := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "lb-install", Secrets: map[string]blueprintv1alpha1.SecretEntry{
				"hcloud": {Data: map[string]string{"token": "${hetzner.token ?? ''}"}},
			}},
		}}

		// When installing
		// Then install succeeds and the optional secret is skipped
		if err := prov.Install(context.Background(), blueprint, false); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if placed {
			t.Error("Expected no secret placed for a nil-resolving optional reference")
		}
	})
}

func TestProvisioner_InstallReadinessWait(t *testing.T) {
	t.Run("WaitsInsideTheApplyStep", func(t *testing.T) {
		// Given a kubernetes manager whose readiness wait marks each kustomization done
		mocks := setupProvisionerMocks(t)
		var waitedFor []string
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			for _, k := range blueprint.Kustomizations {
				waitedFor = append(waitedFor, k.Name)
				layers.Done(k.Name)
			}
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		rec := &eventRecorder{}

		// When installing
		err := prov.Install(presenter.NewContext(context.Background(), rec), createTestBlueprint(), false)

		// Then the wait covers the kustomization and adds no operation beyond the apply step and its one layer
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if strings.Join(waitedFor, ",") != "test-kustomization" {
			t.Errorf("Expected a wait on test-kustomization, got %v", waitedFor)
		}
		if ops := rec.operations(); len(ops) != 2 || ops[0] != "Applying kustomizations" || ops[1] != "test-kustomization" {
			t.Errorf("Unexpected operations %v", ops)
		}
	})

	t.Run("WrapsAWaitFailureAsNotReady", func(t *testing.T) {
		// Given a kubernetes manager whose readiness wait fails
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("wait failed")
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When installing
		err := prov.Install(context.Background(), createTestBlueprint(), false)

		// Then the error wraps ErrKustomizationsNotReady and the cause
		if !errors.Is(err, provisioner.ErrKustomizationsNotReady) || !strings.Contains(err.Error(), "wait failed") {
			t.Errorf("Expected a not-ready error wrapping the cause, got %v", err)
		}
		if errors.Is(err, provisioner.ErrKustomizationFailed) {
			t.Errorf("Expected a wait failure that is not hard not to match ErrKustomizationFailed, got %v", err)
		}
	})

	t.Run("KeepsAHardWaitFailureMatchable", func(t *testing.T) {
		// Given a kubernetes manager whose readiness wait fails with a hard kustomization failure
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("%w: observability BuildFailed", kubernetes.ErrKustomizationFailed)
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When installing
		err := prov.Install(context.Background(), createTestBlueprint(), false)

		// Then the error matches both ErrKustomizationsNotReady and ErrKustomizationFailed
		if !errors.Is(err, provisioner.ErrKustomizationsNotReady) {
			t.Errorf("Expected the error to match ErrKustomizationsNotReady, got %v", err)
		}
		if !errors.Is(err, provisioner.ErrKustomizationFailed) {
			t.Errorf("Expected the error to match ErrKustomizationFailed, got %v", err)
		}
	})
}

func TestProvisioner_Prune(t *testing.T) {
	t.Run("DelegatesToManagerWithGitopsNamespace", func(t *testing.T) {
		// Given a blueprint that vendors CRDs and a manager capturing the prune call
		mocks := setupProvisionerMocks(t)
		var capturedNamespace string
		var capturedBlueprint *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.PruneBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			capturedNamespace = namespace
			capturedBlueprint = blueprint
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		blueprint := createTestBlueprint()
		blueprint.Crds = []string{"example.com_widgets"}

		// When pruning
		if err := prov.Prune(context.Background(), blueprint); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the manager prunes in the gitops namespace with the CRD layer kept
		if capturedNamespace != constants.DefaultGitopsNamespace {
			t.Errorf("Expected namespace %q, got %q", constants.DefaultGitopsNamespace, capturedNamespace)
		}

		if capturedBlueprint == nil {
			t.Fatal("Expected a blueprint to be passed to the manager")
		}
		crdName := blueprintv1alpha1.CrdKustomizationName("")
		found := false
		names := make([]string, 0, len(capturedBlueprint.Kustomizations))
		for _, k := range capturedBlueprint.Kustomizations {
			names = append(names, k.Name)
			if k.Name == crdName {
				found = true
			}
		}
		if !found {
			t.Errorf("Expected synthesized CRD kustomization %q in pruned blueprint, got %v", crdName, names)
		}
	})

	t.Run("NilBlueprintReturnsError", func(t *testing.T) {
		// Given a provisioner with a kubernetes manager
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		// When pruning a nil blueprint
		// Then an error is returned
		if err := prov.Prune(context.Background(), nil); err == nil {
			t.Error("Expected error for nil blueprint")
		}
	})

	t.Run("NilManagerReturnsError", func(t *testing.T) {
		// Given a provisioner whose kubernetes manager is nil
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		prov.KubernetesManager = nil
		// When pruning
		// Then an error is returned
		if err := prov.Prune(context.Background(), createTestBlueprint()); err == nil {
			t.Error("Expected error for nil kubernetes manager")
		}
	})
}

func TestProvisioner_PrunableKustomizations(t *testing.T) {
	t.Run("DelegatesAndReturnsNames", func(t *testing.T) {
		// Given a manager that reports an orphan kustomization
		mocks := setupProvisionerMocks(t)
		var capturedNamespace string
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			capturedNamespace = namespace
			return []string{"old-thing"}, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})

		// When listing prunable kustomizations
		got, err := prov.PrunableKustomizations(createTestBlueprint())
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it delegates against the gitops namespace and returns the names
		if capturedNamespace != constants.DefaultGitopsNamespace {
			t.Errorf("Expected namespace %q, got %q", constants.DefaultGitopsNamespace, capturedNamespace)
		}
		if len(got) != 1 || got[0] != "old-thing" {
			t.Errorf("Expected [old-thing], got %v", got)
		}
	})

	t.Run("NilBlueprintReturnsError", func(t *testing.T) {
		// Given a provisioner with a kubernetes manager
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		// When listing prunable kustomizations for a nil blueprint
		// Then an error is returned
		if _, err := prov.PrunableKustomizations(nil); err == nil {
			t.Error("Expected error for nil blueprint")
		}
	})

	t.Run("NilManagerReturnsError", func(t *testing.T) {
		// Given a provisioner whose kubernetes manager is nil
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		prov.KubernetesManager = nil
		// When listing prunable kustomizations
		// Then an error is returned
		if _, err := prov.PrunableKustomizations(createTestBlueprint()); err == nil {
			t.Error("Expected error for nil kubernetes manager")
		}
	})
}

func TestProvisioner_Uninstall(t *testing.T) {
	t.Run("UninstallsBlueprint", func(t *testing.T) {
		// Given a kubernetes manager that deletes successfully
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.DeleteBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			return nil
		}
		opts := &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Uninstall is called
		blueprint := createTestBlueprint()
		err := prov.Uninstall(context.Background(), blueprint)

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
	})

	t.Run("OrdersResourcesBeforeDisabledInstallTier", func(t *testing.T) {
		// Given a system with a disabled install tier in a blueprint with a CRD layer
		mocks := setupProvisionerMocks(t)
		var deleted *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.DeleteBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			deleted = blueprint
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
		})
		disabled := false
		blueprint := createTestBlueprint()
		blueprint.Crds = []string{"cert-manager"}
		blueprint.FluxSystems = []blueprintv1alpha1.FluxSystem{{
			Name:      "cdn",
			Path:      "cdn",
			Install:   &blueprintv1alpha1.Kustomization{Enabled: &blueprintv1alpha1.BoolExpression{Value: &disabled}},
			Resources: []blueprintv1alpha1.FluxVariant{{}},
		}}

		// When Uninstall is called
		if err := prov.Uninstall(context.Background(), blueprint); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the resources tier depends on the install tier for the delete order
		found := false
		for _, k := range deleted.Kustomizations {
			if k.Name == "cdn-resources" {
				found = slices.Contains(k.DependsOn, "cdn-install")
			}
		}
		if !found {
			t.Errorf("Expected cdn-resources to depend on cdn-install, got %+v", deleted.Kustomizations)
		}
	})

	t.Run("SuccessWithCleanupKustomizations", func(t *testing.T) {
		// Given a kubernetes manager that deletes successfully and one kustomization
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.DeleteBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			return nil
		}
		opts := &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		blueprint := createTestBlueprint()
		blueprint.Kustomizations = []blueprintv1alpha1.Kustomization{
			{
				Name: "test-kustomization",
			},
		}

		// When Uninstall is called
		err := prov.Uninstall(context.Background(), blueprint)

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
	})

	t.Run("SuccessSkipsDestroyFalse", func(t *testing.T) {
		// Given one kustomization with destroy false and one with destroy unset
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.DeleteBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			return nil
		}
		opts := &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		blueprint := createTestBlueprint()
		destroyFalse := false
		blueprint.Kustomizations = []blueprintv1alpha1.Kustomization{
			{
				Name:    "test-kustomization-1",
				Destroy: &blueprintv1alpha1.BoolExpression{Value: &destroyFalse, IsExpr: false},
			},
			{
				Name:    "test-kustomization-2",
				Destroy: nil,
			},
		}

		// When Uninstall is called
		err := prov.Uninstall(context.Background(), blueprint)

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
	})

	t.Run("MaterializesCrdLayerForDestroy", func(t *testing.T) {
		// Given a blueprint whose crds: layer must be torn down with the stack
		mocks := setupProvisionerMocks(t)
		var deleted *blueprintv1alpha1.Blueprint
		mocks.KubernetesManager.DeleteBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			deleted = blueprint
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)
		installed := true
		blueprint := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "core", Install: &blueprintv1alpha1.BoolExpression{Value: &installed}, Crds: []string{"cert-manager-1.16.2"}},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "cert-manager", DependsOn: []string{"crds-core"}}},
		}

		// When uninstalling
		if err := prov.Uninstall(context.Background(), blueprint); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the crds layer is destroyed with prune off so the CRDs survive
		if deleted == nil || len(deleted.Kustomizations) != 2 {
			t.Fatalf("expected crds kustomization included in destroy, got %+v", deleted)
		}
		crd := deleted.Kustomizations[0]
		if crd.Name != "crds-core" || crd.Source != "core" {
			t.Errorf("expected crds-core bound to core, got name=%q source=%q", crd.Name, crd.Source)
		}
		if crd.Prune == nil || *crd.Prune != false || crd.Wait == nil || *crd.Wait != true {
			t.Errorf("expected prune=false wait=true, got prune=%v wait=%v", crd.Prune, crd.Wait)
		}
	})

	t.Run("SkipsWhenKubeconfigMissing", func(t *testing.T) {
		// Given a context with no kubeconfig because the cluster is gone
		mocks := setupProvisionerMocks(t)
		mocks.Runtime.ConfigRoot = t.TempDir()

		var deleteBlueprintCalled bool
		mocks.KubernetesManager.DeleteBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			deleteBlueprintCalled = true
			return nil
		}
		opts := &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Uninstall is called
		err := prov.Uninstall(context.Background(), createTestBlueprint())

		// Then DeleteBlueprint is not called and no error is returned
		if err != nil {
			t.Errorf("Expected no error, got: %v", err)
		}
		if deleteBlueprintCalled {
			t.Error("expected DeleteBlueprint not to run when kubeconfig is missing")
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a provisioner
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)

		// When Uninstall is called
		err := prov.Uninstall(context.Background(), nil)

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for nil blueprint")
		}

		if !strings.Contains(err.Error(), "blueprint not provided") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorNilKubernetesManager", func(t *testing.T) {
		// Given a provisioner whose kubernetes manager is nil
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler)
		prov.KubernetesManager = nil

		// When Uninstall is called
		blueprint := createTestBlueprint()
		err := prov.Uninstall(context.Background(), blueprint)

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for nil kubernetes manager")
		}

		if !strings.Contains(err.Error(), "kubernetes manager not configured") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})

	t.Run("ErrorDeleteBlueprint", func(t *testing.T) {
		// Given a kubernetes manager whose delete fails
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.DeleteBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("delete blueprint failed")
		}
		opts := &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, opts)

		// When Uninstall is called
		blueprint := createTestBlueprint()
		err := prov.Uninstall(context.Background(), blueprint)

		// Then an error is returned
		if err == nil {
			t.Error("Expected error for delete blueprint failure")
		}

		if !strings.Contains(err.Error(), "failed to delete blueprint") {
			t.Errorf("Expected specific error message, got: %v", err)
		}
	})
}

func TestProvisioner_Install_Converge(t *testing.T) {
	newProv := func(mocks *ProvisionerTestMocks, notifier *fluxinfra.MockNotifier) *provisioner.Provisioner {
		return provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager, Notifier: notifier, PollInterval: time.Millisecond})
	}
	converge := func(p *provisioner.Provisioner, ctx context.Context, bp *blueprintv1alpha1.Blueprint, window time.Duration) {
		p.KubernetesManager.(*kubernetes.MockKubernetesManager).WaitForKustomizationsFunc = func(ctx context.Context, _ *blueprintv1alpha1.Blueprint, _ kubernetes.KustomizationReporter) error {
			select {
			case <-ctx.Done():
			case <-time.After(window):
			}
			return nil
		}
		if err := p.Install(ctx, bp, false); err != nil {
			t.Fatalf("Install failed: %v", err)
		}
	}

	t.Run("ReportsEachKustomizationAsAChildStep", func(t *testing.T) {
		// Given one kustomization that becomes Ready on the second read and one that never does
		mocks := setupProvisionerMocks(t)
		var reads int
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			reads++
			return map[string]bool{"pki-base": reads >= 2, "dns": false}, nil
		}
		bp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "pki-base"}, {Name: "dns"}}}
		rec := &eventRecorder{}
		mark := -1
		prov := newProv(mocks, fluxinfra.NewMockNotifier())
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, _ *blueprintv1alpha1.Blueprint, _ kubernetes.KustomizationReporter) error {
			time.Sleep(50 * time.Millisecond)
			mark = rec.count()
			return nil
		}

		// When Install converges while the readiness wait runs
		if err := prov.Install(presenter.NewContext(context.Background(), rec), bp, false); err != nil {
			t.Fatalf("Install failed: %v", err)
		}

		// Then the ready kustomization's step ends during the wait and the unready one's only after it
		ends := map[string]int{}
		for i, e := range rec.events {
			if e.Kind == presenter.KindApplied || e.Kind == presenter.KindFailed {
				ends[e.Message] = i
			}
		}
		if pki, ok := ends["pki-base"]; !ok || pki >= mark {
			t.Errorf("expected pki-base to end before the wait returned at %d, got %v", mark, ends)
		}
		if dns, ok := ends["dns"]; ok && dns < mark {
			t.Errorf("expected dns to stay open until the wait returned at %d, got %v", mark, ends)
		}
	})

	t.Run("HidesKustomizationsBlockedOnADependency", func(t *testing.T) {
		// Given a kustomization that never becomes Ready and one that depends on it
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			return map[string]bool{"pki-base": false, "dns": false}, nil
		}
		bp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "pki-base"},
			{Name: "dns", DependsOn: []string{"pki-base"}},
		}}
		rec := &eventRecorder{}

		// When converging with a short timeout
		converge(newProv(mocks, fluxinfra.NewMockNotifier()), presenter.NewContext(context.Background(), rec), bp, 30*time.Millisecond)

		// Then only the reconciling kustomization appears, and the blocked one never does
		if ops := rec.operations(); !reflect.DeepEqual(ops, []string{"Applying kustomizations", "pki-base"}) {
			t.Errorf("expected only pki-base to appear, got %v", ops)
		}
	})

	t.Run("DrivesNotReadyKustomizationsAndForcesStalledHelmReleases", func(t *testing.T) {
		// Given a kustomization not Ready on the first read then Ready, owning a stalled HelmRelease
		mocks := setupProvisionerMocks(t)
		var reads int
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			reads++
			out := make(map[string]bool)
			for _, n := range names {
				out[n] = reads >= 2
			}
			return out, nil
		}
		mocks.KubernetesManager.GetHelmReleasesForKustomizationFunc = func(name, namespace string) ([]helmv2.HelmRelease, error) {
			return []helmv2.HelmRelease{{
				ObjectMeta: metav1.ObjectMeta{Namespace: "system-lb", Name: "hcloud-ccm"},
				Status:     helmv2.HelmReleaseStatus{Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionFalse}}},
			}}, nil
		}
		notifier := fluxinfra.NewMockNotifier()
		var reconciledK [][]string
		var forcedRefs [][]fluxinfra.HelmReleaseRef
		var forcedFlags []bool
		notifier.ReconcileKustomizationsFunc = func(ctx context.Context, names []string) error {
			reconciledK = append(reconciledK, names)
			return nil
		}
		notifier.ReconcileHelmReleasesFunc = func(ctx context.Context, refs []fluxinfra.HelmReleaseRef, force bool) error {
			forcedRefs = append(forcedRefs, refs)
			forcedFlags = append(forcedFlags, force)
			return nil
		}
		bp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "lb-install"}}}

		// When converging
		converge(newProv(mocks, notifier), context.Background(), bp, time.Second)
		// Then lb-install is reconciled and its stalled HelmRelease is force-reconciled
		if len(reconciledK) == 0 || !slices.Contains(reconciledK[0], "lb-install") {
			t.Errorf("expected lb-install reconciled, got %v", reconciledK)
		}
		if len(forcedRefs) == 0 || forcedRefs[0][0].Name != "hcloud-ccm" || !forcedFlags[0] {
			t.Errorf("expected stalled HR force-reconciled, got refs=%v force=%v", forcedRefs, forcedFlags)
		}
	})

	t.Run("ReturnsImmediatelyWhenAllReady", func(t *testing.T) {
		// Given everything already Ready
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			out := make(map[string]bool)
			for _, n := range names {
				out[n] = true
			}
			return out, nil
		}
		notifier := fluxinfra.NewMockNotifier()
		nudged := false
		notifier.ReconcileKustomizationsFunc = func(ctx context.Context, names []string) error {
			nudged = true
			return nil
		}
		bp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "lb-install"}}}

		// When converging
		converge(newProv(mocks, notifier), context.Background(), bp, time.Second)
		// Then no kustomization is reconciled
		if nudged {
			t.Error("expected no reconcile when everything is already Ready")
		}
	})

	t.Run("LeavesHealthyHelmReleasesUntouched", func(t *testing.T) {
		// Given a not-ready kustomization whose HelmRelease is nonetheless Ready
		mocks := setupProvisionerMocks(t)
		var reads int
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			reads++
			out := make(map[string]bool)
			for _, n := range names {
				out[n] = reads >= 2
			}
			return out, nil
		}
		mocks.KubernetesManager.GetHelmReleasesForKustomizationFunc = func(name, namespace string) ([]helmv2.HelmRelease, error) {
			return []helmv2.HelmRelease{{
				ObjectMeta: metav1.ObjectMeta{Namespace: "system-lb", Name: "healthy"},
				Status:     helmv2.HelmReleaseStatus{Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue}}},
			}}, nil
		}
		notifier := fluxinfra.NewMockNotifier()
		forcedAny := false
		notifier.ReconcileHelmReleasesFunc = func(ctx context.Context, refs []fluxinfra.HelmReleaseRef, force bool) error {
			forcedAny = true
			return nil
		}
		bp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "lb-install"}}}

		// When converging
		converge(newProv(mocks, notifier), context.Background(), bp, time.Second)
		// Then the healthy HelmRelease is not force-reconciled
		if forcedAny {
			t.Error("expected healthy HelmRelease left untouched")
		}
	})
}

func TestProvisioner_Install_NudgeFrontier(t *testing.T) {
	// crds Ready; lb depends on crds (frontier); gateway depends on the not-ready lb (blocked, not frontier).
	bp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
		{Name: "crds"},
		{Name: "lb-install", DependsOn: []string{"crds"}},
		{Name: "gateway-install", DependsOn: []string{"lb-install"}},
	}}
	newProv := func(mocks *ProvisionerTestMocks, notifier *fluxinfra.MockNotifier) *provisioner.Provisioner {
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, _ *blueprintv1alpha1.Blueprint, _ kubernetes.KustomizationReporter) error {
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Millisecond):
			}
			return nil
		}
		return provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager, Notifier: notifier, PollInterval: time.Millisecond})
	}

	t.Run("NudgesOnlyNotReadyFrontierAndNeverReadyOrBlocked", func(t *testing.T) {
		// Given crds Ready, lb-install not Ready, and gateway-install blocked on lb-install
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			return map[string]bool{"crds": true, "lb-install": false, "gateway-install": false}, nil
		}
		notifier := fluxinfra.NewMockNotifier()
		var nudgedNames [][]string
		notifier.ReconcileKustomizationsFunc = func(ctx context.Context, names []string) error {
			nudgedNames = append(nudgedNames, names)
			return nil
		}

		// When Install converges
		_ = newProv(mocks, notifier).Install(context.Background(), bp, false)
		// Then only the not-ready frontier member lb-install is reconciled
		if len(nudgedNames) != 1 || !slices.Equal(nudgedNames[0], []string{"lb-install"}) {
			t.Errorf("expected only lb-install nudged, got %v", nudgedNames)
		}
	})

	t.Run("DuplicateNameIsQueriedOnce", func(t *testing.T) {
		// Given a blueprint that declares the Ready crds kustomization twice
		dup := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "crds"},
			{Name: "crds"},
			{Name: "lb-install", DependsOn: []string{"crds"}},
		}}
		mocks := setupProvisionerMocks(t)
		var queried []string
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			queried = names
			return map[string]bool{"crds": true, "lb-install": false}, nil
		}
		notifier := fluxinfra.NewMockNotifier()

		// When Install converges
		_ = newProv(mocks, notifier).Install(context.Background(), dup, false)
		// Then each name is queried once
		if len(queried) != 2 || !slices.Contains(queried, "crds") || !slices.Contains(queried, "lb-install") {
			t.Errorf("expected [crds lb-install] queried once each, got %v", queried)
		}
	})

	t.Run("NudgesEachFrontierMemberOnlyOnce", func(t *testing.T) {
		// Given lb-install stays not Ready behind a Ready crds kustomization
		mocks := setupProvisionerMocks(t)
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			return map[string]bool{"crds": true, "lb-install": false, "gateway-install": false}, nil
		}
		notifier := fluxinfra.NewMockNotifier()
		calls := 0
		notifier.ReconcileKustomizationsFunc = func(ctx context.Context, names []string) error {
			calls++
			return nil
		}

		// When Install converges over many rounds with lb-install still not Ready
		_ = newProv(mocks, notifier).Install(context.Background(), bp, false)

		// Then lb-install is reconciled only on the first round
		if calls != 1 {
			t.Errorf("expected the frontier member nudged once, got %d nudges", calls)
		}
	})
}

func TestProvisioner_Install_ConvergeNames(t *testing.T) {
	install := func(t *testing.T, bp *blueprintv1alpha1.Blueprint) []string {
		t.Helper()
		mocks := setupProvisionerMocks(t)
		var queried []string
		mocks.KubernetesManager.GetKustomizationReadinessFunc = func(names []string) (map[string]bool, error) {
			queried = names
			out := make(map[string]bool)
			for _, n := range names {
				out[n] = true
			}
			return out, nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager, Notifier: fluxinfra.NewMockNotifier(), PollInterval: time.Millisecond})
		if err := prov.Install(context.Background(), bp, false); err != nil {
			t.Fatalf("Install failed: %v", err)
		}
		return queried
	}

	t.Run("DeduplicatesACollidingName", func(t *testing.T) {
		// Given a blueprint where a kustomization name appears twice
		bp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "crds-core"},
			{Name: "crds-core"},
			{Name: "lb-install"},
		}}

		// When Install converges the blueprint
		names := install(t, bp)

		// Then the readiness query names the duplicate once
		if !slices.Equal(names, []string{"crds-core", "lb-install"}) {
			t.Errorf("expected deduplicated [crds-core lb-install], got %v", names)
		}
	})

	t.Run("SkipsDestroyOnlyRegardlessOfADuplicateNonDestroyOnlyEntry", func(t *testing.T) {
		// Given a name declared once as a normal kustomization and once as destroyOnly
		destroyOnly := true
		bp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{
			{Name: "a"},
			{Name: "a", DestroyOnly: &destroyOnly},
		}}

		// When Install converges the blueprint
		names := install(t, bp)

		// Then the readiness query names it once
		if !slices.Equal(names, []string{"a"}) {
			t.Errorf("expected [a], got %v", names)
		}
	})
}

func TestProvisioner_SuspendOnce(t *testing.T) {
	setup := func(t *testing.T, mode string) (*ProvisionerTestMocks, *provisioner.Provisioner, *int) {
		t.Helper()
		mocks := setupProvisionerMocks(t)
		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "gitops.mode" {
				return mode
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		suspended := 0
		mocks.KubernetesManager.SuspendBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			suspended++
			return nil
		}
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager})
		return mocks, prov, &suspended
	}

	t.Run("InstallSuspendsInOnceMode", func(t *testing.T) {
		// Given gitops.mode is once
		_, prov, suspended := setup(t, "once")

		// When the blueprint is installed
		err := prov.Install(context.Background(), createTestBlueprint(), false)

		// Then the blueprint is suspended once
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if *suspended != 1 {
			t.Errorf("expected 1 suspend, got %d", *suspended)
		}
	})

	t.Run("ApplyKustomizeSuspendsInOnceMode", func(t *testing.T) {
		// Given gitops.mode is once
		_, prov, suspended := setup(t, "once")

		// When one kustomization is applied
		err := prov.ApplyKustomize(context.Background(), createTestBlueprint(), "test-kustomization")

		// Then the blueprint is suspended once
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if *suspended != 1 {
			t.Errorf("expected 1 suspend, got %d", *suspended)
		}
	})

	t.Run("DoesNotSuspendInOtherModes", func(t *testing.T) {
		for _, mode := range []string{"", "pull", "push", "continuous"} {
			// Given a mode other than once
			_, prov, suspended := setup(t, mode)

			// When the blueprint is installed
			err := prov.Install(context.Background(), createTestBlueprint(), false)

			// Then nothing is suspended
			if err != nil {
				t.Fatalf("mode %q: expected no error, got %v", mode, err)
			}
			if *suspended != 0 {
				t.Errorf("mode %q: expected no suspend, got %d", mode, *suspended)
			}
		}
	})

	t.Run("DoesNotSuspendWhenWaitFails", func(t *testing.T) {
		// Given once mode and a failed readiness wait
		mocks, prov, suspended := setup(t, "once")
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("wait failed")
		}

		// When the blueprint is installed
		err := prov.Install(context.Background(), createTestBlueprint(), false)

		// Then the install fails and nothing is suspended
		if err == nil {
			t.Fatal("expected an error")
		}
		if *suspended != 0 {
			t.Errorf("expected no suspend, got %d", *suspended)
		}
	})

	t.Run("ReturnsSuspendError", func(t *testing.T) {
		// Given once mode and a failing suspend
		mocks, prov, _ := setup(t, "once")
		mocks.KubernetesManager.SuspendBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("boom")
		}

		// When the blueprint is installed
		err := prov.Install(context.Background(), createTestBlueprint(), false)

		// Then the error names the suspend step
		if err == nil || !strings.Contains(err.Error(), "failed to suspend flux") {
			t.Fatalf("expected suspend error, got %v", err)
		}
	})
}

func TestProvisioner_SourceDigestInCluster(t *testing.T) {
	const repository = "oci://ghcr.io/windsorcli/core"
	setup := func(t *testing.T, url string) (*provisioner.Provisioner, *string, *string) {
		t.Helper()
		mocks := setupProvisionerMocks(t)
		gotName, gotNamespace := new(string), new(string)
		mocks.KubernetesManager.GetOCIRepositoryDigestFunc = func(name, namespace string) (string, string, error) {
			*gotName, *gotNamespace = name, namespace
			return url, "sha256:abc", nil
		}
		return provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{KubernetesManager: mocks.KubernetesManager}), gotName, gotNamespace
	}

	t.Run("ReadsTheOCIRepositoryOfTheGitopsNamespace", func(t *testing.T) {
		// Given a cluster OCIRepository of the same repository that holds a digest
		prov, gotName, gotNamespace := setup(t, repository)

		// When the digest of the source is read
		got, err := prov.SourceDigestInCluster("core", repository)

		// Then the manager reads the OCIRepository of that name and returns its digest
		if err != nil || got != "sha256:abc" {
			t.Fatalf("Expected sha256:abc, got %q (%v)", got, err)
		}
		if *gotName != "core" || *gotNamespace == "" {
			t.Errorf("Unexpected read %q in %q", *gotName, *gotNamespace)
		}
	})

	t.Run("ReturnsEmptyWhenTheClusterURLIsAnotherRepository", func(t *testing.T) {
		// Given a cluster OCIRepository that points at another repository
		prov, _, _ := setup(t, "oci://ghcr.io/other/core")

		// When the digest of the source is read
		got, err := prov.SourceDigestInCluster("core", repository)

		// Then the digest is empty, so the caller resolves the tag
		if err != nil || got != "" {
			t.Errorf("Expected an empty digest, got %q (%v)", got, err)
		}
	})
}

func TestProvisioner_FluxSystemsWithoutCrds(t *testing.T) {
	setup := func(t *testing.T) (*ProvisionerTestMocks, *provisioner.Provisioner, *blueprintv1alpha1.Blueprint) {
		t.Helper()
		mocks := setupProvisionerMocks(t)
		prov := provisioner.NewProvisioner(mocks.Runtime, mocks.BlueprintHandler, &provisioner.Provisioner{
			KubernetesManager: mocks.KubernetesManager,
			FluxStack:         mocks.FluxStack,
		})
		bp := createTestBlueprint()
		bp.Kustomizations = nil
		bp.FluxSystems = []blueprintv1alpha1.FluxSystem{{
			Name:      "pki",
			Install:   &blueprintv1alpha1.Kustomization{},
			Resources: []blueprintv1alpha1.FluxVariant{{}},
		}}
		return mocks, prov, bp
	}
	want := []string{"pki-install", "pki-resources"}
	namesOf := func(bp *blueprintv1alpha1.Blueprint) []string {
		var names []string
		for _, k := range bp.Kustomizations {
			names = append(names, k.Name)
		}
		return names
	}

	t.Run("InstallAppliesTheTiers", func(t *testing.T) {
		// Given a blueprint with a flux system and no CRD layer
		mocks, prov, bp := setup(t)
		var applied []string
		mocks.KubernetesManager.ApplyBlueprintFunc = func(got *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = namesOf(got)
			return nil
		}

		// When the blueprint is installed
		if err := prov.Install(context.Background(), bp, false); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Then the manager applies both tiers
		if !slices.Equal(applied, want) {
			t.Errorf("expected %v applied, got %v", want, applied)
		}
	})

	t.Run("ApplyKustomizeFindsATier", func(t *testing.T) {
		// Given a blueprint with a flux system and no CRD layer
		mocks, prov, bp := setup(t)
		var applied []string
		mocks.KubernetesManager.ApplyBlueprintFunc = func(got *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = namesOf(got)
			return nil
		}

		// When one tier is applied by name
		if err := prov.ApplyKustomize(context.Background(), bp, "pki-resources"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Then the manager applies that tier only
		if !slices.Equal(applied, []string{"pki-resources"}) {
			t.Errorf("expected pki-resources applied, got %v", applied)
		}
	})

	t.Run("PruneKeepsTheTiers", func(t *testing.T) {
		// Given a blueprint with a flux system and no CRD layer
		mocks, prov, bp := setup(t)
		var pruned, listed []string
		mocks.KubernetesManager.PruneBlueprintFunc = func(got *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = namesOf(got)
			return nil
		}
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(got *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			listed = namesOf(got)
			return nil, nil
		}

		// When the prune set is listed and pruned
		if _, err := prov.PrunableKustomizations(bp); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if err := prov.Prune(context.Background(), bp); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Then the manager sees both tiers as declared
		if !slices.Equal(listed, want) || !slices.Equal(pruned, want) {
			t.Errorf("expected %v declared, got list %v and prune %v", want, listed, pruned)
		}
	})

	t.Run("UninstallDeletesTheTiers", func(t *testing.T) {
		// Given a blueprint with a flux system and no CRD layer
		mocks, prov, bp := setup(t)
		var deleted []string
		mocks.KubernetesManager.DeleteBlueprintFunc = func(got *blueprintv1alpha1.Blueprint, namespace string) error {
			deleted = namesOf(got)
			return nil
		}

		// When the blueprint is uninstalled
		if err := prov.Uninstall(context.Background(), bp); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Then the manager deletes both tiers
		if !slices.Equal(deleted, want) {
			t.Errorf("expected %v deleted, got %v", want, deleted)
		}
	})

	t.Run("PlanSeesTheTiers", func(t *testing.T) {
		// Given a blueprint with a flux system and no CRD layer
		mocks, prov, bp := setup(t)
		var planned []string
		mocks.FluxStack.PlanFunc = func(got *blueprintv1alpha1.Blueprint, componentID string) error {
			planned = namesOf(got)
			return nil
		}

		// When a tier is planned
		if err := prov.PlanKustomization(bp, "pki-install"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Then the flux stack sees both tiers
		if !slices.Equal(planned, want) {
			t.Errorf("expected %v planned, got %v", want, planned)
		}
	})
}
