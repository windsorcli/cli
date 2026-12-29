// The apply tests check each write, each path that deletes an object, and each class of an apply that fails.

package directory_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/integration/fakes"
	"github.com/windsorcli/cli/pkg/provisioner/directory"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// =============================================================================
// Test Setup
// =============================================================================

// registryLogin is the data of a Secret with another type than dbSecret.
const registryLogin = `{"auths":{"r.example.test":{"auth":"aW52ZW50ZWQ6aW52ZW50ZWQ="}}}`

// deletes returns the resource and the name of each delete request, in order.
func deletes(s *setup) []string {
	result := []string{}
	for _, r := range s.cluster.Requests() {
		if r.Verb == "delete" {
			result = append(result, r.Resource+"/"+r.Name)
		}
	}
	return result
}

// afterWrite calls run one time, after the first accepted write of the resource.
func afterWrite(s *setup, resource string, run func()) {
	done := false
	s.cluster.After(func(r fakes.Request) {
		if !done && r.Resource == resource && (r.Verb == "patch" || r.Verb == "delete") {
			done = true
			run()
		}
	})
}

// removeSecrets removes the Secrets from the input.
func (s *setup) removeSecrets(t *testing.T) {
	t.Helper()
	s.secrets = nil
	if err := os.Remove(s.path("input/secrets.json")); err != nil {
		t.Fatal(err)
	}
}

// addOldLayer adds the Kustomization old, with a source that has a login, and a ConfigMap.
func addOldLayer(s *setup) {
	s.input.Blueprint.ConfigMaps = sharedConfigMap()
	s.input.Blueprint.Sources = append(s.input.Blueprint.Sources, outcomev1.BlueprintSource{
		Name: "extra", URL: "https://git.example.test/extra", SecretName: "extra-login",
		Ref: &outcomev1.BlueprintReference{Branch: "main"},
	})
	s.input.Blueprint.Kustomize = append(s.input.Blueprint.Kustomize,
		outcomev1.BlueprintKustomization{Name: "old", Source: "extra"})
	login := dbSecret()
	login.Name, login.Namespaces = "extra-login", []string{fluxNamespace}
	s.secrets = []outcomev1.Secret{login}
	s.cluster.Build("old", "apps_config__ConfigMap")
}

// removeOldLayer removes what addOldLayer added.
func (s *setup) removeOldLayer(t *testing.T) {
	t.Helper()
	s.input.Blueprint.ConfigMaps = nil
	s.input.Blueprint.Sources = s.input.Blueprint.Sources[:1]
	s.input.Blueprint.Kustomize = s.input.Blueprint.Kustomize[:1]
	s.removeSecrets(t)
	s.input.PreviousSecrets = []outcomev1.ObjectName{{Namespace: fluxNamespace, Name: "extra-login"}}
}

// expectChanged fails the test when a document has another value of clusterChanged.
func expectChanged(t *testing.T, document *outcomev1.Document, expected bool) {
	t.Helper()
	if document.ClusterChanged == nil || *document.ClusterChanged != expected {
		t.Errorf("expected clusterChanged to be %v, got %v", expected, document.ClusterChanged)
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestApply(t *testing.T) {
	t.Run("WritesEachObjectAndWaitsForFlux", func(t *testing.T) {
		// Given the plan of a new blueprint
		s := newSetup(t)
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.layer().Substitutions = map[string]string{"domain": "example.test"}
		plan := s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		document := s.apply(t)

		// Then each change is applied, and the Kustomization is ready
		expectChanges(t, document, lines(plan)...)
		expectChanged(t, document, true)
		if document.PlanDigest != plan.PlanDigest || document.InputDigest != plan.InputDigest {
			t.Error("expected the digests of the plan")
		}
		if health := layerOf(t, document, "apps").Health; health == nil || health.Ready != "True" {
			t.Errorf("expected a ready Kustomization, got %+v", health)
		}
		if s.cluster.Get("Secret", "apps", "db") == nil || s.registry.Pulls() != 1 {
			t.Error("expected the Secret in the cluster and no pull from the apply")
		}
		if first := s.cluster.Writes()[0]; first.Resource != "secrets" {
			t.Errorf("expected the Secret before the other objects, got %v", first)
		}
	})

	t.Run("UsesOnlyTheRightsThatItNeeds", func(t *testing.T) {
		// Given a Secret that a Deployment reads and a source that leaves
		s := newInstalled(t, func(s *setup) {
			s.secrets = []outcomev1.Secret{dbSecret()}
			s.input.Blueprint.Sources = append(s.input.Blueprint.Sources, outcomev1.BlueprintSource{
				Name: "extra", URL: "https://git.example.test/extra", Ref: &outcomev1.BlueprintReference{Branch: "main"},
			})
		})
		s.input.Blueprint.Sources = s.input.Blueprint.Sources[:1]
		s.secrets[0].Data["password"] = "invented-password-2"
		s.cluster.Put(t, "apps/v1", "Deployment", "apps", "reader", map[string]any{"spec": map[string]any{
			"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
				"name": "main", "envFrom": []any{map[string]any{"secretRef": map[string]any{"name": "db"}}},
			}}}},
		}})
		s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		s.apply(t)

		// Then it sends only get, list, patch, and delete, and it rolls the Deployment
		rolled := false
		for _, r := range s.cluster.Requests() {
			if !slices.Contains([]string{"get", "list", "patch", "delete"}, r.Verb) {
				t.Errorf("expected no request with the verb %s, got %v", r.Verb, r)
			}
			rolled = rolled || (r.Verb == "patch" && r.Resource == "deployments" && r.Name == "reader")
		}
		if !rolled {
			t.Error("expected a patch of the Deployment that reads the Secret")
		}
	})

	t.Run("WritesNothingWhenThePlanHasNoChange", func(t *testing.T) {
		// Given a plan with no change
		s := newInstalled(t)
		s.plan(t)

		// When the apply runs
		document := s.apply(t)

		// Then the cluster gets no write
		expectChanges(t, document)
		expectChanged(t, document, false)
		if writes := s.cluster.Writes(); len(writes) != 0 {
			t.Errorf("expected no write, got %v", writes)
		}
	})

	t.Run("WritesASecretThatThePlanCouldNotRead", func(t *testing.T) {
		// Given a plan without the right to read Secrets
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.secrets[0].Data["password"] = "invented-password-2"
		refuse(s, "", "secrets", forbidden)
		s.plan(t)
		s.cluster.Fail(nil)

		// When the apply runs with that right
		document := s.apply(t)

		// Then it writes the Secret and keeps the action of the plan
		expectChanges(t, document, "unknown windsor Secret apps/db")
		expectChanged(t, document, true)
	})

	t.Run("RefusesToWriteASecretThatItCannotRead", func(t *testing.T) {
		// Given a Secret of a person, and a plan and an apply without the right to read it
		s := newInstalled(t)
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.cluster.Put(t, "v1", "Secret", "apps", "db", map[string]any{"data": map[string]any{"mine": "eA=="}})
		refuse(s, "get", "secrets", forbidden)
		s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		document, err := s.tryApply(t)

		// Then it writes nothing
		expectFailure(t, document, err, outcomev1.ClassClusterForbidden, "does not permit windsor to read")
		expectChanged(t, document, false)
		if writes := s.cluster.Writes(); len(writes) != 0 {
			t.Errorf("expected no write, got %v", writes)
		}
	})

	t.Run("RefusesToReplaceASecretThatThePlanCouldNotRead", func(t *testing.T) {
		// Given a Secret of another type, and a plan without the right to read it
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.secrets[0].Data = map[string]string{".dockerconfigjson": registryLogin}
		refuse(s, "", "secrets", forbidden)
		s.plan(t)
		s.cluster.Fail(nil)
		s.cluster.Forget()

		// When the apply runs with that right
		document, err := s.tryApply(t)

		// Then it changes nothing, because the plan does not show the delete
		expectFailure(t, document, err, outcomev1.ClassPlanDiffers, "windsor must delete the Secret apps/db to change it")
		expectChanged(t, document, false)
		if writes := s.cluster.Writes(); len(writes) != 0 {
			t.Errorf("expected no write, got %v", writes)
		}
	})

	t.Run("WaitsForTheEndOfAnObjectBeforeItCreatesIt", func(t *testing.T) {
		// Given a Secret that a person deleted, and that goes after some reads
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		leave(t, s, "Secret", "apps", "db")
		s.plan(t)
		reads := 0
		s.cluster.After(func(r fakes.Request) {
			if r.Verb == "get" && r.Resource == "secrets" {
				if reads++; reads == 3 {
					s.cluster.Remove("Secret", "apps", "db")
				}
			}
		})

		// When the apply runs
		document := s.apply(t)

		// Then the new Secret is in the cluster
		expectChanges(t, document, "create windsor Secret apps/db")
		if secret := s.cluster.Get("Secret", "apps", "db"); secret == nil || secret.GetDeletionTimestamp() != nil {
			t.Error("expected a new Secret")
		}
	})

	t.Run("PlacesASecretWhenItsNamespaceAppears", func(t *testing.T) {
		// Given a Secret for a namespace that the Kustomization creates
		s := newSetup(t)
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.secrets[0].Namespaces = []string{"later"}
		s.plan(t)
		afterWrite(s, "kustomizations", func() { s.cluster.Put(t, "v1", "Namespace", "", "later", nil) })

		// When the apply runs
		s.apply(t)

		// Then the Secret is in the namespace
		if s.cluster.Get("Secret", "later", "db") == nil {
			t.Error("expected the Secret in the new namespace")
		}
	})
}

func TestApply_Deletes(t *testing.T) {
	t.Run("RemovesAKustomizationAndItsObjects", func(t *testing.T) {
		// Given a blueprint that lost two Kustomizations, one of which depends on the other
		s := newInstalled(t, func(s *setup) {
			s.input.Blueprint.Kustomize = append(s.input.Blueprint.Kustomize,
				outcomev1.BlueprintKustomization{Name: "base", Source: "core"},
				outcomev1.BlueprintKustomization{Name: "top", Source: "core", DependsOn: []string{"base"}})
			s.push(t, map[string][]string{"apps": {settings, web}, "base": {settings}, "top": {web}})
			s.cluster.Build("top", "apps_job_apps_Deployment")
			s.cluster.Build("base", "apps_config__ConfigMap")
		})
		s.cluster.Put(t, "v1", "ConfigMap", "apps", "config", nil)
		s.input.Blueprint.Kustomize = s.input.Blueprint.Kustomize[:1]
		s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		document := s.apply(t)

		// Then the dependent goes first, and Flux deletes the objects
		expectChanges(t, document,
			"delete flux ConfigMap apps/config", "delete flux Deployment apps/job",
			"delete windsor Kustomization system-gitops/base", "delete windsor Kustomization system-gitops/top")
		if actual := deletes(s); !slices.Equal(actual, []string{"kustomizations/top", "kustomizations/base"}) {
			t.Errorf("expected top before base, got %v", actual)
		}
		if s.cluster.Get("ConfigMap", "apps", "config") != nil ||
			s.cluster.Get("Kustomization", fluxNamespace, "apps") == nil {
			t.Error("expected only the objects of the removed Kustomizations to go")
		}
	})

	t.Run("RemovesEachObjectThatTheBlueprintLost", func(t *testing.T) {
		// Given a blueprint that lost a source, a ConfigMap, a placed ConfigMap, and a Secret
		s := newInstalled(t, func(s *setup) {
			s.secrets = []outcomev1.Secret{dbSecret()}
			s.input.Blueprint.Sources = append(s.input.Blueprint.Sources,
				outcomev1.BlueprintSource{Name: "extra", URL: s.url("core"), Digest: s.input.Blueprint.Sources[0].Digest})
			s.input.Blueprint.ConfigMaps = sharedConfigMap()
			s.layer().ConfigMaps = map[string]outcomev1.BlueprintConfigMap{"placed": {Namespaces: []string{"apps"}}}
		})
		s.input.Blueprint.Sources = s.input.Blueprint.Sources[:1]
		s.input.Blueprint.ConfigMaps = nil
		s.layer().ConfigMaps = nil
		s.removeSecrets(t)
		s.input.PreviousSecrets = []outcomev1.ObjectName{{Namespace: "apps", Name: "db"}}
		s.cluster.Put(t, "v1", "Secret", "apps", "person", nil)
		s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		s.apply(t)

		// Then exactly these objects are gone
		actual := deletes(s)
		slices.Sort(actual)
		if !slices.Equal(actual, []string{"configmaps/placed", "configmaps/shared", "ocirepositories/extra", "secrets/db"}) {
			t.Errorf("expected four deletes, got %v", actual)
		}
		if s.cluster.Get("Secret", "apps", "person") == nil {
			t.Error("expected the Secret of a person to stay")
		}
	})

	t.Run("RemovesTheOldKindOfASource", func(t *testing.T) {
		// Given a source that changes from Git to OCI
		s := newSetup(t)
		oci := s.input.Blueprint.Sources[0]
		s.input.Blueprint.Sources[0] = outcomev1.BlueprintSource{
			Name: "core", URL: "https://git.example.test/core", Ref: &outcomev1.BlueprintReference{Branch: "main"},
		}
		s.plan(t)
		s.apply(t)
		s.input.Blueprint.Sources[0] = oci
		s.plan(t)

		// When the apply runs
		document := s.apply(t)

		// Then the Git source is gone
		expectChanges(t, document,
			"delete windsor GitRepository system-gitops/core",
			"change windsor Kustomization system-gitops/apps",
			"create windsor OCIRepository system-gitops/core")
		if s.cluster.Get("GitRepository", fluxNamespace, "core") != nil {
			t.Error("expected no Git source")
		}
	})

	t.Run("KeepsAPreviousSecretThatThePlanCouldNotRead", func(t *testing.T) {
		// Given a Secret that left the blueprint, and a plan without the right to read it
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.removeSecrets(t)
		s.input.PreviousSecrets = []outcomev1.ObjectName{{Namespace: "apps", Name: "db"}}
		refuse(s, "", "secrets", forbidden)
		s.plan(t)
		s.cluster.Fail(nil)

		// When the apply runs with that right
		document := s.apply(t)

		// Then the Secret stays and the output says so
		expectChanges(t, document, "unknown windsor Secret apps/db pending")
		if s.cluster.Get("Secret", "apps", "db") == nil {
			t.Error("expected the Secret to stay")
		}
		if !strings.Contains(s.out.String(), "windsor keeps the Secret apps/db, because the plan could not read it.") {
			t.Errorf("expected a warning, got %s", s.out.String())
		}
	})

	t.Run("KeepsTheObjectsThatAKeptKustomizationCanUse", func(t *testing.T) {
		for name, change := range map[string]func(*unstructured.Unstructured){
			"NewObject": func(object *unstructured.Unstructured) {
				status, _ := object.Object["status"].(map[string]any)
				status["inventory"] = map[string]any{"entries": []any{
					map[string]any{"id": "apps_data__PersistentVolumeClaim", "v": "v1"},
				}}
			},
			"FluxDeploysIt": func(object *unstructured.Unstructured) {
				object.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "parent"})
			},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a Kustomization that leaves with its objects, and that changes while the apply waits
				s := newInstalled(t, addOldLayer)
				s.removeOldLayer(t)
				s.layer().Interval = "7m"
				s.plan(t)
				afterWrite(s, "kustomizations", func() {
					s.cluster.Change(t, "Kustomization", fluxNamespace, "old", change)
				})

				// When the apply runs
				document := s.apply(t)

				// Then the Kustomization, its source, its ConfigMap, and its Secret stay
				expectChanges(t, document,
					"delete flux ConfigMap apps/config",
					"delete windsor ConfigMap system-gitops/shared pending",
					"delete windsor GitRepository system-gitops/extra pending",
					"change windsor Kustomization system-gitops/apps",
					"delete windsor Kustomization system-gitops/old pending",
					"delete windsor Secret system-gitops/extra-login pending")
				if actual := deletes(s); len(actual) != 0 {
					t.Errorf("expected no delete, got %v", actual)
				}
				text := "windsor keeps the GitRepository system-gitops/extra, because the Kustomization old stays"
				if !strings.Contains(s.out.String(), text) {
					t.Errorf("expected the warning %q, got %s", text, s.out.String())
				}
			})
		}
	})

	t.Run("KeepsTheObjectsOfAKustomizationThatFluxDeploys", func(t *testing.T) {
		// Given a Kustomization that left the input after Flux took it, and a source that it does not use
		s := newInstalled(t, addOldLayer, func(s *setup) {
			s.input.Blueprint.Sources = append(s.input.Blueprint.Sources, outcomev1.BlueprintSource{
				Name: "spare", URL: "https://git.example.test/spare", Ref: &outcomev1.BlueprintReference{Branch: "main"},
			})
		})
		s.cluster.Change(t, "Kustomization", fluxNamespace, "old", func(object *unstructured.Unstructured) {
			labels := object.GetLabels()
			labels["kustomize.toolkit.fluxcd.io/name"] = "parent"
			object.SetLabels(labels)
		})
		s.removeOldLayer(t)
		s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		document := s.apply(t)

		// Then it deletes only the source that the Kustomization does not use
		expectChanges(t, document,
			"delete windsor GitRepository system-gitops/spare",
			"change windsor Kustomization system-gitops/apps")
		if actual := deletes(s); !slices.Equal(actual, []string{"gitrepositories/spare"}) {
			t.Errorf("expected one delete, got %v", actual)
		}
	})

	t.Run("KeepsAKustomizationThatGrewAfterThePlan", func(t *testing.T) {
		// Given a removed Kustomization that gets one more object while the apply waits
		s := newInstalled(t, func(s *setup) {
			s.input.Blueprint.Kustomize = append(s.input.Blueprint.Kustomize,
				outcomev1.BlueprintKustomization{Name: "old", Source: "core"})
			s.push(t, map[string][]string{"apps": {settings, web}, "old": {settings}})
			s.cluster.Build("old", "apps_config__ConfigMap")
		})
		s.cluster.Put(t, "v1", "ConfigMap", "apps", "config", nil)
		s.input.Blueprint.Kustomize = s.input.Blueprint.Kustomize[:1]
		s.layer().Interval = "7m"
		s.plan(t)
		afterWrite(s, "kustomizations", func() {
			s.cluster.Change(t, "Kustomization", fluxNamespace, "old", func(object *unstructured.Unstructured) {
				status, _ := object.Object["status"].(map[string]any)
				status["inventory"] = map[string]any{"entries": []any{
					map[string]any{"id": "apps_config__ConfigMap", "v": "v1"},
					map[string]any{"id": "apps_data__PersistentVolumeClaim", "v": "v1"},
				}}
			})
		})

		// When the apply runs
		document := s.apply(t)

		// Then the Kustomization stays, and the document says that windsor did not delete it
		if !slices.Contains(lines(document), "delete windsor Kustomization system-gitops/old pending") {
			t.Errorf("expected a delete that is not applied, got %v", lines(document))
		}
		if s.cluster.Get("Kustomization", fluxNamespace, "old") == nil {
			t.Error("expected the Kustomization to stay")
		}
	})

	t.Run("CreatesASecretOfAnotherTypeAgain", func(t *testing.T) {
		// Given the plan of a Secret whose type changes
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.secrets[0].Data = map[string]string{".dockerconfigjson": registryLogin}
		s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		document := s.apply(t)

		// Then the Secret has the new type
		expectChanges(t, document, "delete windsor Secret apps/db recreate")
		if actual := deletes(s); !slices.Equal(actual, []string{"secrets/db"}) {
			t.Errorf("expected one delete, got %v", actual)
		}
		if secret := s.cluster.Get(
			"Secret",
			"apps",
			"db",
		); secret == nil ||
			secret.Object["type"] != "kubernetes.io/dockerconfigjson" {
			t.Error("expected a Secret with the type kubernetes.io/dockerconfigjson")
		}
	})

	t.Run("CreatesAnImmutableConfigMapAgain", func(t *testing.T) {
		// Given an immutable ConfigMap that gets other data
		s := newInstalled(t, func(s *setup) {
			s.input.Blueprint.ConfigMaps = sharedConfigMap()
		})
		s.cluster.Change(
			t,
			"ConfigMap",
			fluxNamespace,
			"shared",
			func(o *unstructured.Unstructured) { o.Object["immutable"] = true },
		)
		s.input.Blueprint.ConfigMaps["shared"].Data["a"] = "c"
		s.plan(t)

		// When the apply runs
		document := s.apply(t)

		// Then the ConfigMap has the new data
		expectChanges(t, document, "delete windsor ConfigMap system-gitops/shared recreate")
		data, _, _ := unstructured.NestedStringMap(s.cluster.Get("ConfigMap", fluxNamespace, "shared").Object, "data")
		if data["a"] != "c" {
			t.Errorf("expected the new data, got %v", data)
		}
	})

	t.Run("ResumesASuspendedKustomizationBeforeItsDelete", func(t *testing.T) {
		// Given a suspended Kustomization that left the blueprint
		s := newInstalled(t)
		s.cluster.Change(t, "Kustomization", fluxNamespace, "apps", func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(o.Object, true, "spec", "suspend")
		})
		s.input.Blueprint.Kustomize = nil
		s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		s.apply(t)

		// Then a patch comes before the delete
		writes := s.cluster.Writes()
		if len(writes) != 2 || writes[0].Verb != "patch" || writes[1].Verb != "delete" {
			t.Errorf("expected a patch and a delete, got %v", writes)
		}
	})

	t.Run("KeepsAnObjectThatFluxOwnsNow", func(t *testing.T) {
		// Given a ConfigMap that Flux takes after the checks of the apply
		s := newInstalled(t, func(s *setup) {
			s.input.Blueprint.ConfigMaps = sharedConfigMap()
		})
		s.input.Blueprint.ConfigMaps = nil
		s.push(
			t,
			map[string][]string{
				"apps": {settings, web, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x, namespace: apps}\n"},
			},
		)
		s.plan(t)
		afterWrite(s, "ocirepositories", func() {
			s.cluster.Change(t, "ConfigMap", fluxNamespace, "shared", func(o *unstructured.Unstructured) {
				o.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps"})
			})
		})

		// When the apply runs
		document := s.apply(t)

		// Then windsor keeps the object and says so
		if !slices.Contains(lines(document), "delete windsor ConfigMap system-gitops/shared pending") {
			t.Errorf("expected a delete that is not applied, got %v", lines(document))
		}
		if s.cluster.Get("ConfigMap", fluxNamespace, "shared") == nil ||
			!strings.Contains(s.out.String(), "windsor keeps the ConfigMap") {
			t.Errorf("expected the ConfigMap and a message, got %s", s.out.String())
		}
	})

	t.Run("SucceedsWhenFluxNeedsMoreTimeForADelete", func(t *testing.T) {
		// Given a Kustomization whose delete does not finish
		s := newInstalled(t)
		s.input.Blueprint.Kustomize = nil
		s.plan(t)
		s.cluster.Keep("kustomize.toolkit.fluxcd.io", "Kustomization", fluxNamespace, "apps")
		s.now = step(time.Minute)

		// When the apply runs
		document := s.apply(t)

		// Then the API server accepted the delete, and the output has a warning
		if !slices.Contains(lines(document), deleteLayer) ||
			!strings.Contains(s.out.String(), "The delete continues in the cluster.") {
			t.Errorf("expected an applied delete and a warning, got %v\n%s", lines(document), s.out.String())
		}
	})

	t.Run("FailsWhenAnObjectDoesNotGoBeforeItsCreate", func(t *testing.T) {
		// Given a Secret of another type that the API server does not remove
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.secrets[0].Data = map[string]string{".dockerconfigjson": registryLogin}
		s.plan(t)
		s.cluster.Keep("", "Secret", "apps", "db")
		s.now = step(10 * time.Second)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then it fails, and the cluster changed
		expectFailure(t, document, err, outcomev1.ClassWriteRefused, "did not remove the Secret apps/db")
		expectChanged(t, document, true)
	})

	t.Run("DeletesNothingWhenAKustomizationIsNotReady", func(t *testing.T) {
		// Given a removed ConfigMap and a Kustomization that fails
		s := newInstalled(t, func(s *setup) {
			s.input.Blueprint.ConfigMaps = sharedConfigMap()
		})
		s.input.Blueprint.ConfigMaps = nil
		s.layer().Timeout = "50ms"
		s.cluster.Break("apps", "the build failed")
		s.plan(t)
		s.cluster.Forget()

		// When the apply runs
		document, err := s.tryApply(t)

		// Then it fails and keeps the ConfigMap
		expectFailure(t, document, err, outcomev1.ClassNotReady, "Kustomization apps is not ready after 50ms")
		if actual := deletes(s); len(actual) != 0 {
			t.Errorf("expected no delete, got %v", actual)
		}
	})

	t.Run("FailsWhenTheAPIServerRefusesADelete", func(t *testing.T) {
		// Given an API server that refuses a delete
		s := newInstalled(t)
		s.input.Blueprint.Kustomize = nil
		s.plan(t)
		refuse(s, "delete", "", func(r schema.GroupResource, name string) error {
			return apierrors.NewForbidden(r, name, errPolicy)
		})

		// When the apply runs
		document, err := s.tryApply(t)

		// Then the delete is not applied
		expectFailure(t, document, err, outcomev1.ClassWriteRefused, "Kustomization")
		if !slices.Contains(lines(document), deleteLayer+" pending") {
			t.Errorf("expected a delete that is not applied, got %v", lines(document))
		}
	})
}

func TestApply_Checks(t *testing.T) {
	t.Run("FailsWhenThePlanIsNotOfThisState", func(t *testing.T) {
		for name, test := range map[string]struct {
			change func(*setup)
			text   string
		}{
			"InputChanged": {func(s *setup) {
				s.input.Blueprint.ConfigMaps = map[string]outcomev1.BlueprintConfigMap{"shared": {}}
				s.write(t)
			}, "The input is not the input of the plan."},
			"InventoryChanged": {func(s *setup) {
				s.cluster.Change(t, "Kustomization", fluxNamespace, "apps", func(o *unstructured.Unstructured) {
					entries := []any{map[string]any{"id": webID, "v": "v1"}}
					_ = unstructured.SetNestedSlice(o.Object, entries, "status", "inventory", "entries")
				})
			}, "The objects of the Kustomization apps changed after the plan."},
			"ObjectChanged": {func(s *setup) {
				s.cluster.Change(t, "OCIRepository", fluxNamespace, "core", func(o *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(o.Object, "oci://other.example.test/core", "spec", "url")
				})
			}, "The cluster changed after the plan."},
			"SecretChanged": {func(s *setup) {
				s.cluster.Change(t, "Secret", "apps", "db", func(o *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(o.Object, "b3RoZXI=", "data", "password")
				})
			}, "The cluster changed after the plan."},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a change after the plan
				s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
				s.plan(t)
				test.change(s)
				s.cluster.Forget()

				// When the apply runs
				document, err := s.tryApply(t)

				// Then it fails before the first write
				expectFailure(t, document, err, outcomev1.ClassPlanDiffers, test.text)
				expectChanged(t, document, false)
				if writes := s.cluster.Writes(); len(writes) != 0 {
					t.Errorf("expected no write, got %v", writes)
				}
			})
		}
	})

	t.Run("FailsForAPlanFileThatIsNotAGoodPlan", func(t *testing.T) {
		for name, test := range map[string]struct{ content, text string }{
			"IsMissing":         {"", "plan"},
			"IsNotJSON":         {"{", "The plan file is not valid JSON for this schema."},
			"HasAnotherVersion": {`{"schemaVersion":2}`, "The plan file has the schema version 2"},
			"IsAFailedPlan": {`{"schemaVersion":1,"command":"plan","result":"Failed"}`,
				"is not the outcome of a plan that succeeded"},
			"IsAnApply": {`{"schemaVersion":1,"command":"apply","result":"Succeeded"}`,
				"is not the outcome of a plan that succeeded"},
		} {
			t.Run(name, func(t *testing.T) {
				// Given another file in the place of the plan
				s := newSetup(t)
				s.write(t)
				if test.content != "" {
					if err := os.WriteFile(s.path("plan.json"), []byte(test.content), 0o600); err != nil {
						t.Fatal(err)
					}
				}

				// When the apply runs
				document, err := s.tryApply(t)

				// Then it fails and does not read the cluster
				expectFailure(t, document, err, outcomev1.ClassInputInvalid, test.text)
				expectChanged(t, document, false)
				if requests := s.cluster.Requests(); len(requests) != 0 {
					t.Errorf("expected no request, got %v", requests)
				}
			})
		}
	})

	t.Run("RefusesToReplaceThePlanFile", func(t *testing.T) {
		// Given one path for the plan and the outcome
		s := newSetup(t)
		s.plan(t)
		options := directory.Options{
			Dir:         s.path("input"),
			PlanFile:    s.path("plan.json"),
			OutcomeFile: filepath.Join(s.root, "input", "..", "plan.json"),
		}

		// When the apply runs
		err := directory.Apply(s.ctx, options)

		// Then it fails and keeps the plan
		if err == nil || !strings.Contains(err.Error(), "is also an input of the run") {
			t.Errorf("expected an error about the path, got %v", err)
		}
		if _, err := os.Stat(s.path("plan.json")); err != nil {
			t.Errorf("expected the plan file, got %v", err)
		}
	})
}

func TestApply_Failures(t *testing.T) {
	t.Run("FailsWithTheClassOfTheWrite", func(t *testing.T) {
		for name, test := range map[string]struct {
			err         func(schema.GroupResource, string) error
			class, text string
		}{
			"RulesForbidTheWrite": {forbidden, outcomev1.ClassClusterForbidden, "does not permit windsor to write"},
			"WebhookRefusesTheWrite": {func(r schema.GroupResource, name string) error {
				return apierrors.NewForbidden(r, name, errPolicy)
			}, outcomev1.ClassWriteRefused, "refused the write"},
			"ObjectIsNotValid": {func(schema.GroupResource, string) error {
				return apierrors.NewBadRequest("the field is not valid")
			}, outcomev1.ClassWriteRefused, "refused the write"},
		} {
			t.Run(name, func(t *testing.T) {
				// Given an API server that refuses the source
				s := newSetup(t)
				s.plan(t)
				refuse(s, "patch", "ocirepositories", test.err)

				// When the apply runs
				document, err := s.tryApply(t)

				// Then it fails with the source as the object, and no change is applied
				expectFailure(t, document, err, test.class, test.text)
				expectChanged(t, document, true)
				if document.Error.Object == nil || document.Error.Object.Kind != "OCIRepository" {
					t.Errorf("expected the source as the object, got %+v", document.Error.Object)
				}
				expectChanges(
					t,
					document,
					"create windsor Kustomization system-gitops/apps pending",
					"create windsor OCIRepository system-gitops/core pending",
				)
			})
		}
	})

	t.Run("FailsWhenTheClusterDoesNotAnswerAWrite", func(t *testing.T) {
		// Given an API server that stops before the first write
		s := newSetup(t)
		s.plan(t)
		refuse(s, "patch", "", unavailable)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then the document says that the cluster can have a change
		expectFailure(t, document, err, outcomev1.ClassClusterUnavailable, "did not answer the write")
		expectChanged(t, document, true)
	})

	t.Run("StopsBetweenTwoWrites", func(t *testing.T) {
		// Given a stop signal after the first write
		s := newSetup(t)
		s.plan(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s.ctx = ctx
		afterWrite(s, "ocirepositories", cancel)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then the document has the write that ended, and no other write started
		expectFailure(t, document, err, outcomev1.ClassStopped, "stop")
		expectChanged(t, document, true)
		expectChanges(t, document,
			"create windsor Kustomization system-gitops/apps pending", "create windsor OCIRepository system-gitops/core")
		if s.cluster.Get("Kustomization", fluxNamespace, "apps") != nil {
			t.Error("expected no Kustomization")
		}
	})

	t.Run("EndsAReplacementBeforeItStops", func(t *testing.T) {
		// Given a stop signal between the delete and the create of a Secret
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.secrets[0].Data = map[string]string{".dockerconfigjson": registryLogin}
		s.layer().Interval = "7m"
		s.plan(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s.ctx = ctx
		afterWrite(s, "secrets", cancel)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then the Secret is in the cluster again, and no other write started
		expectFailure(t, document, err, outcomev1.ClassStopped, "stop")
		expectChanges(t, document,
			"change windsor Kustomization system-gitops/apps pending", "delete windsor Secret apps/db recreate")
		if s.cluster.Get("Secret", "apps", "db") == nil {
			t.Error("expected the new Secret")
		}
	})

	t.Run("ReportsASecretWhoseOldKeysStay", func(t *testing.T) {
		// Given a Secret with a key of a person, and an API server that refuses the second write
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.cluster.Change(t, "Secret", "apps", "db", func(object *unstructured.Unstructured) {
			data, _ := object.Object["data"].(map[string]any)
			data["extra"] = "YQ=="
		})
		s.secrets[0].Data["password"] = "invented-password-2"
		s.plan(t)
		writes := 0
		s.cluster.Fail(func(r fakes.Request) error {
			if r.Verb == "patch" && r.Resource == "secrets" {
				if writes++; writes == 2 {
					return forbidden(schema.GroupResource{Resource: r.Resource}, r.Name)
				}
			}
			return nil
		})

		// When the apply runs
		document, err := s.tryApply(t)

		// Then the apply fails, and the document says that the Secret changed
		expectFailure(t, document, err, outcomev1.ClassClusterForbidden, "to write Secret apps/db")
		expectChanges(t, document, "change windsor Secret apps/db")
		expectChanged(t, document, true)
	})

	t.Run("NamesTheSecretWhoseWorkloadsItCannotRestart", func(t *testing.T) {
		// Given access rules that do not permit a read of Deployments
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.secrets[0].Data["password"] = "invented-password-2"
		s.plan(t)
		refuse(s, "", "deployments", forbidden)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then the message names the Secret and the cause
		expectFailure(t, document, err, outcomev1.ClassClusterForbidden,
			"windsor cannot restart the workloads that use the Secret apps/db: ")
	})

	t.Run("StopsInTheWait", func(t *testing.T) {
		// Given a stop signal while Flux does not reconcile
		s := newSetup(t)
		s.cluster.Stall("apps")
		s.plan(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s.ctx = ctx
		afterWrite(s, "kustomizations", cancel)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then each write is applied, and the health is unknown
		expectFailure(t, document, err, outcomev1.ClassStopped, "stop")
		if health := layerOf(
			t,
			document,
			"apps",
		).Health; health == nil || health.Ready != "Unknown" ||
			health.Reason != outcomev1.ReasonNotObserved {
			t.Errorf("expected an unknown health, got %+v", health)
		}
	})

	t.Run("ReportsAKustomizationThatIsNotReady", func(t *testing.T) {
		// Given a Kustomization that Flux cannot build
		s := newSetup(t)
		s.layer().Timeout = "50ms"
		s.cluster.Break("apps", "the build failed")
		s.plan(t)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then the document has the condition of Flux and the object
		expectFailure(t, document, err, outcomev1.ClassNotReady, "Kustomization apps is not ready after 50ms")
		if health := layerOf(
			t,
			document,
			"apps",
		).Health; health.Ready != "False" || health.Reason != "BuildFailed" ||
			health.Message != "the build failed" {
			t.Errorf("expected the condition of Flux, got %+v", health)
		}
		if document.Error.Object == nil || document.Error.Object.Name != "apps" {
			t.Errorf("expected the Kustomization as the object, got %+v", document.Error.Object)
		}
	})

	t.Run("StartsAFailedHelmReleaseAgain", func(t *testing.T) {
		// Given a Kustomization with a failed HelmRelease and a ready one, and a new Secret
		s := newInstalled(t, func(s *setup) {
			s.cluster.Build("apps", webID,
				"apps_failed_helm.toolkit.fluxcd.io_HelmRelease",
				"apps_good_helm.toolkit.fluxcd.io_HelmRelease")
		})
		for name, status := range map[string]string{"failed": "False", "good": "True"} {
			s.cluster.Put(t, "helm.toolkit.fluxcd.io/v2", "HelmRelease", "apps", name, map[string]any{
				"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": status}}},
			})
		}
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.plan(t)

		// When the apply runs
		s.apply(t)

		// Then only the failed release has the request, with one value in both annotations
		failed := s.cluster.Get("HelmRelease", "apps", "failed").GetAnnotations()
		forced := failed["reconcile.fluxcd.io/forceAt"]
		if forced == "" || forced != failed["reconcile.fluxcd.io/requestedAt"] {
			t.Errorf("expected a request to start the failed release again, got %v", failed)
		}
		if good := s.cluster.Get("HelmRelease", "apps", "good").GetAnnotations(); len(good) != 0 {
			t.Errorf("expected no request for the ready release, got %v", good)
		}
	})

	t.Run("ReportsANamespaceThatNobodyCreates", func(t *testing.T) {
		// Given a Secret for a namespace that does not come
		s := newSetup(t)
		s.layer().Timeout = "50ms"
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.secrets[0].Namespaces = []string{"absent"}
		s.plan(t)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then it fails, and the Secret is not applied
		expectFailure(t, document, err, outcomev1.ClassNotReady, "The namespace absent of the Secret")
		if !slices.Contains(lines(document), "create windsor Secret absent/db pending") {
			t.Errorf("expected a Secret that is not applied, got %v", lines(document))
		}
	})

	t.Run("ContinuesAfterAShortOutage", func(t *testing.T) {
		// Given an API server that does not answer three reads of the wait
		s := newSetup(t)
		s.plan(t)
		waiting, failures := false, 0
		afterWrite(s, "kustomizations", func() { waiting = true })
		s.cluster.Fail(func(r fakes.Request) error {
			if waiting && r.Verb == "get" && failures < 3 {
				failures++
				return apierrors.NewServiceUnavailable("the server is not ready")
			}
			return nil
		})

		// When the apply runs
		s.apply(t)

		// Then the wait had the three failures
		if failures != 3 {
			t.Errorf("expected three failures, got %d", failures)
		}
	})

	t.Run("FailsAfterALongOutage", func(t *testing.T) {
		// Given an API server that stops while the apply waits
		s := newSetup(t)
		s.plan(t)
		waiting := false
		afterWrite(s, "kustomizations", func() { waiting = true })
		s.cluster.Fail(func(r fakes.Request) error {
			if waiting && r.Verb == "get" {
				return apierrors.NewServiceUnavailable("the server is not ready")
			}
			return nil
		})
		s.now = step(5 * time.Second)

		// When the apply runs
		document, err := s.tryApply(t)

		// Then it fails with a class that the caller can try again
		expectFailure(t, document, err, outcomev1.ClassClusterUnavailable, "did not answer")
		expectChanged(t, document, true)
	})
}

var errPolicy = policyError{}

// policyError has the text of an admission webhook.
type policyError struct{}

// Error returns the text.
func (policyError) Error() string {
	return "a policy denied the request"
}

func TestAwait(t *testing.T) {
	t.Run("PanicsInTheCaller", func(t *testing.T) {
		// Given a request that panics
		request := func() (int, error) { panic("invented panic") }
		defer func() {
			// Then the caller can recover the panic
			if actual := recover(); actual != "invented panic" {
				t.Errorf("expected the panic of the request, got %v", actual)
			}
		}()

		// When the caller waits for the request
		_, err := directory.Await(context.Background(), request)
		t.Errorf("expected a panic, got %v", err)
	})
}
