// The plan tests check each change that a plan lists and each class of a plan that fails.

package directory_test

import (
	"context"
	"encoding/base64"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	outcomev1 "github.com/windsorcli/cli/api/outcome/v1"
	"github.com/windsorcli/cli/integration/fakes"
	"github.com/windsorcli/cli/pkg/provisioner/directory"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// =============================================================================
// Test Setup
// =============================================================================

const (
	changeSource = "change windsor OCIRepository system-gitops/core"
	deleteLayer  = "delete windsor Kustomization system-gitops/apps"
)

// dbSecret is a Secret with an invented password for the Kustomization apps.
func dbSecret() outcomev1.Secret {
	return outcomev1.Secret{
		Name: "db", Kustomization: "apps", Namespaces: []string{"apps"},
		Data: map[string]string{"password": "invented-password"},
	}
}

// refuse makes the API server refuse the requests that match with the given error.
func refuse(s *setup, verb, resource string, err func(schema.GroupResource, string) error) {
	s.cluster.Fail(func(r fakes.Request) error {
		if (verb == "" || r.Verb == verb) && (resource == "" || r.Resource == resource) {
			return err(schema.GroupResource{Group: r.Group, Resource: r.Resource}, r.Name)
		}
		return nil
	})
}

// forbidden is the answer of the API server when the access rules do not permit a request.
func forbidden(resource schema.GroupResource, name string) error {
	return apierrors.NewForbidden(resource, name, errAccess)
}

// unavailable is the answer of an API server that cannot serve a request now.
func unavailable(schema.GroupResource, string) error {
	return apierrors.NewServiceUnavailable("the server is not ready")
}

var errAccess = accessError{}

// accessError has the text of the Kubernetes access rules.
type accessError struct{}

// Error returns the text.
func (accessError) Error() string {
	return `User "windsor" cannot get resource`
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestPlan(t *testing.T) {
	t.Run("ListsEachObjectOfANewBlueprint", func(t *testing.T) {
		// Given a blueprint that is not in the cluster
		s := newSetup(t)
		s.secrets = []outcomev1.Secret{dbSecret()}
		s.layer().Substitutions = map[string]string{"domain": "example.test"}

		// When a plan runs
		document := s.plan(t)

		// Then it lists a create of each object that windsor writes
		expectChanges(t, document,
			"create windsor ConfigMap system-gitops/values-apps",
			"create windsor Kustomization system-gitops/apps",
			"create windsor OCIRepository system-gitops/core",
			"create windsor Secret apps/db")
		if document.Counts.Create != 4 || document.PlanDigest == "" || document.InputDigest == "" {
			t.Errorf("expected four creates and both digests, got %+v", document)
		}
		if document.Context == nil || document.Context.ID != "prod8k2" || len(document.Sources) != 1 {
			t.Errorf("expected the context and the source, got %+v", document)
		}
		if deletes := layerOf(t, document, "apps").Deletes; deletes.Status != outcomev1.DeletesKnown {
			t.Errorf("expected known deletes, got %+v", deletes)
		}
	})

	t.Run("OnlyReadsAndNeverListsSecrets", func(t *testing.T) {
		// Given a cluster with a Secret that left the blueprint
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.secrets = []outcomev1.Secret{
			{Name: "new", Kustomization: "apps", Data: map[string]string{"a": "invented-value"}},
		}
		s.input.PreviousSecrets = []outcomev1.ObjectName{{Namespace: "apps", Name: "db"}}

		// When a plan runs
		s.plan(t)

		// Then each request is a get or a list, and no list is for Secrets
		if writes := s.cluster.Writes(); len(writes) != 0 {
			t.Errorf("expected no write, got %v", writes)
		}
		for _, r := range s.cluster.Requests() {
			if r.Resource == "secrets" && r.Verb != "get" {
				t.Errorf("expected only a get of a Secret, got %v", r)
			}
		}
	})

	t.Run("ListsNoChangeWhenTheClusterHasTheBlueprint", func(t *testing.T) {
		// Given a blueprint that is in the cluster
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })

		// When a plan runs
		document := s.plan(t)

		// Then it lists no change, and the Kustomization has its inventory digest
		expectChanges(t, document)
		if layerOf(t, document, "apps").InventoryDigest == "" {
			t.Error("expected an inventory digest")
		}
	})

	t.Run("ListsADeleteOfAnObjectThatLeavesTheBuild", func(t *testing.T) {
		// Given a source that no longer has the ConfigMap
		s := newInstalled(t)
		s.push(t, map[string][]string{"apps": {web}})

		// When a plan runs
		document := s.plan(t)

		// Then Flux deletes the ConfigMap
		expectChanges(t, document, "delete flux ConfigMap apps/settings", changeSource)
		if document.Changes[0].Kustomization != "apps" {
			t.Errorf("expected the Kustomization of the delete, got %+v", document.Changes[0])
		}
	})

	t.Run("MarksADeleteThatRemovesOtherObjects", func(t *testing.T) {
		// Given an inventory with a Namespace, a CustomResourceDefinition, a HelmRelease, and a Kustomization
		s := newInstalled(t, func(s *setup) {
			s.cluster.Build("apps", webID, "_old__Namespace",
				"_things.example.test_apiextensions.k8s.io_CustomResourceDefinition",
				"apps_chart_helm.toolkit.fluxcd.io_HelmRelease",
				"apps_child_kustomize.toolkit.fluxcd.io_Kustomization")
		})

		// When a plan runs
		document := s.plan(t)

		// Then each delete says that it cascades
		expectChanges(t, document,
			"delete flux CustomResourceDefinition /things.example.test cascades",
			"delete flux HelmRelease apps/chart cascades",
			"delete flux Kustomization apps/child cascades",
			"delete flux Namespace /old cascades")
	})

	t.Run("ListsNoDeleteWhenFluxDoesNotPrune", func(t *testing.T) {
		// Given a Kustomization with prune false whose build loses an object
		keep := false
		s := newInstalled(t, func(s *setup) { s.layer().Prune = &keep })
		s.push(t, map[string][]string{"apps": {web}})

		// When a plan runs
		document := s.plan(t)

		// Then the plan has only the change of the source
		expectChanges(t, document, changeSource)
	})

	t.Run("ListsTheDeletesOfAKustomizationThatLeft", func(t *testing.T) {
		// Given a blueprint without its Kustomization
		s := newInstalled(t)
		s.input.Blueprint.Kustomize = nil

		// When a plan runs
		document := s.plan(t)

		// Then windsor deletes the Kustomization, and Flux deletes its objects
		expectChanges(t, document,
			"delete flux ConfigMap apps/settings", "delete flux Deployment apps/web", deleteLayer)
		if deletes := layerOf(t, document, "apps").Deletes; deletes.Status != outcomev1.DeletesKnown {
			t.Errorf("expected known deletes, got %+v", deletes)
		}
	})

	t.Run("ListsAnOrphanWhenPruneIsFalse", func(t *testing.T) {
		// Given an input with prune false that lost a Kustomization, a source, and a Secret
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.input = outcomev1.Input{
			SchemaVersion: 1, Context: s.input.Context,
			PreviousSecrets: []outcomev1.ObjectName{{Namespace: "apps", Name: "db"}},
		}
		s.secrets = nil

		// When a plan runs
		if err := os.Remove(s.path("input/secrets.json")); err != nil {
			t.Fatal(err)
		}
		document := s.plan(t)

		// Then the plan deletes nothing and names the Kustomization
		expectChanges(t, document)
		if len(document.Orphans) != 1 || document.Orphans[0].Name != "apps" {
			t.Errorf("expected the orphan apps, got %v", document.Orphans)
		}
	})

	t.Run("DeletesTheObjectsThatWindsorWroteAndTheBlueprintLost", func(t *testing.T) {
		// Given a blueprint that lost a source, a ConfigMap, and two placed objects
		s := newInstalled(t, func(s *setup) {
			s.secrets = []outcomev1.Secret{dbSecret()}
			s.input.Blueprint.Sources = append(
				s.input.Blueprint.Sources,
				outcomev1.BlueprintSource{
					Name: "extra",
					URL:  "https://git.example.test/extra",
					Ref:  &outcomev1.BlueprintReference{Branch: "main"},
				},
			)
			s.input.Blueprint.ConfigMaps = sharedConfigMap()
			s.layer().ConfigMaps = map[string]outcomev1.BlueprintConfigMap{
				"placed": {Namespaces: []string{"apps"}, Data: map[string]string{"a": "b"}},
			}
		})
		s.input.Blueprint.Sources = s.input.Blueprint.Sources[:1]
		s.input.Blueprint.ConfigMaps = nil
		s.layer().ConfigMaps = nil
		s.secrets = []outcomev1.Secret{
			{
				Name: "other", Kustomization: "apps",
				Namespaces: []string{"apps"}, Data: map[string]string{"a": "invented-value"},
			},
		}
		s.input.PreviousSecrets = []outcomev1.ObjectName{{Namespace: "apps", Name: "db"}, {Namespace: "apps", Name: "absent"}}

		// When a plan runs
		document := s.plan(t)

		// Then windsor deletes these objects, and not a previous Secret that is absent
		for _, line := range []string{
			"delete windsor ConfigMap apps/placed", "delete windsor ConfigMap system-gitops/shared",
			"delete windsor GitRepository system-gitops/extra", "delete windsor Secret apps/db",
		} {
			if !slices.Contains(lines(document), line) {
				t.Errorf("expected %q in\n%s", line, strings.Join(lines(document), "\n"))
			}
		}
		if document.Counts.Delete != 4 {
			t.Errorf("expected four deletes, got %d", document.Counts.Delete)
		}
	})

	t.Run("KeepsTheObjectsOfOtherOwners", func(t *testing.T) {
		// Given objects of another context, of Flux, and of a person
		s := newInstalled(t)
		for name, labels := range map[string]any{
			"other": map[string]any{"windsorcli.dev/context-id": "test111", "windsorcli.dev/written-by": "windsor"},
			"flux": map[string]any{"windsorcli.dev/context-id": "prod8k2", "windsorcli.dev/written-by": "windsor",
				"kustomize.toolkit.fluxcd.io/name": "apps"},
			"person": map[string]any{"windsorcli.dev/context-id": "prod8k2"},
		} {
			fields := map[string]any{"metadata": map[string]any{"labels": labels}}
			s.cluster.Put(t, "v1", "ConfigMap", fluxNamespace, name, fields)
			s.cluster.Put(t, "source.toolkit.fluxcd.io/v1", "OCIRepository", fluxNamespace, name, fields)
		}

		// When a plan runs
		document := s.plan(t)

		// Then it lists no delete
		expectChanges(t, document)
	})

	t.Run("PlacesASecretNameInTheNamespacesOfEachKustomization", func(t *testing.T) {
		// Given two Kustomizations that each have the Secret db with its namespaces
		s := newSetup(t)
		s.push(t, map[string][]string{"apps": {settings}, "other": {settings}})
		s.input.Blueprint.Kustomize = append(s.input.Blueprint.Kustomize,
			outcomev1.BlueprintKustomization{Name: "other", Source: "core"})
		first, second := dbSecret(), dbSecret()
		second.Namespaces, second.Kustomization = []string{"other"}, "other"
		s.secrets = []outcomev1.Secret{first, second}

		// When a plan runs
		document := s.plan(t)

		// Then the plan creates one Secret in each namespace
		expectChanges(t, document,
			"create windsor Kustomization system-gitops/apps",
			"create windsor Kustomization system-gitops/other",
			"create windsor OCIRepository system-gitops/core",
			"create windsor Secret apps/db",
			"create windsor Secret other/db")
	})

	t.Run("RefusesASecretNameThatItCannotPlace", func(t *testing.T) {
		// Given two Kustomizations that each have the Secret db without its namespaces
		s := newSetup(t)
		s.input.Blueprint.Kustomize = append(s.input.Blueprint.Kustomize,
			outcomev1.BlueprintKustomization{Name: "other", Source: "core"})
		first, second := dbSecret(), dbSecret()
		first.Namespaces, second.Namespaces, second.Kustomization = nil, nil, "other"
		s.secrets = []outcomev1.Secret{first, second}

		// When a plan runs
		document, err := s.tryPlan(t)

		// Then the plan asks for the namespaces
		expectFailure(t, document, err, outcomev1.ClassInputInvalid,
			"The input has the Secret db more than one time without namespaces. Set its namespaces.")
	})

	t.Run("RefusesAnObjectThatWindsorDidNotCreate", func(t *testing.T) {
		for kind, prepare := range map[string]func(*setup){
			"Secret": func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} },
			"ConfigMap": func(s *setup) {
				s.layer().ConfigMaps = map[string]outcomev1.BlueprintConfigMap{"db": {Namespaces: []string{"apps"}}}
			},
		} {
			t.Run(kind, func(t *testing.T) {
				// Given an object of a person with the name of an object in the blueprint
				s := newSetup(t)
				prepare(s)
				s.cluster.Put(t, "v1", kind, "apps", "db", nil)

				// When a plan runs
				document, err := s.tryPlan(t)

				// Then the plan fails
				expectFailure(t, document, err, outcomev1.ClassInputInvalid,
					"The "+kind+" apps/db exists, and windsor did not create it.")
			})
		}
	})

	t.Run("KeepsAPreviousSecretThatIsNotFromThisContext", func(t *testing.T) {
		for name, labels := range map[string]map[string]string{
			"NoOwner":        {"windsorcli.dev/context-id": "prod8k2"},
			"AnotherContext": {"windsorcli.dev/secret-owner": "apps", "windsorcli.dev/context-id": "other"},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a previous Secret that another writer made
				s := newInstalled(t)
				s.input.PreviousSecrets = []outcomev1.ObjectName{{Namespace: "apps", Name: "db"}}
				s.cluster.Put(t, "v1", "Secret", "apps", "db", map[string]any{"metadata": map[string]any{"labels": labels}})

				// When a plan runs
				document := s.plan(t)

				// Then the plan keeps the Secret and says so
				expectChanges(t, document)
				if !strings.Contains(s.out.String(), "windsor keeps the Secret apps/db, because windsor did not create it.") {
					t.Errorf("expected a warning, got %s", s.out.String())
				}
			})
		}
	})

	t.Run("CreatesAnObjectThatIsOnItsWayOut", func(t *testing.T) {
		// Given a Secret that a person deletes, and that a finalizer keeps
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		leave(t, s, "Secret", "apps", "db")

		// When a plan runs
		document := s.plan(t)

		// Then the plan creates the Secret
		expectChanges(t, document, "create windsor Secret apps/db")
	})

	t.Run("RefusesASecretThatTwoKustomizationsPutInOneNamespace", func(t *testing.T) {
		// Given two entries for one Secret, and one that takes the namespace from the build
		s := newSetup(t)
		first, second := dbSecret(), dbSecret()
		second.Namespaces = nil
		s.secrets = []outcomev1.Secret{first, second}

		// When a plan runs
		document, err := s.tryPlan(t)

		// Then the plan fails
		expectFailure(t, document, err, outcomev1.ClassInputInvalid, "The input makes the Secret apps/db two times.")
	})

	t.Run("RecreatesASecretWhoseTypeChanges", func(t *testing.T) {
		// Given a Secret that becomes a registry login
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.secrets[0].Data = map[string]string{
			".dockerconfigjson": `{"auths":{"r.example.test":{"auth":"aW52ZW50ZWQ6aW52ZW50ZWQ="}}}`,
		}

		// When a plan runs
		document := s.plan(t)

		// Then the plan has one delete of the Secret that says recreate
		expectChanges(t, document, "delete windsor Secret apps/db recreate")
	})

	t.Run("RecreatesAnImmutableConfigMapOnlyForOtherData", func(t *testing.T) {
		// Given two immutable ConfigMaps, one of which gets other data
		s := newInstalled(t, func(s *setup) {
			s.layer().ConfigMaps = map[string]outcomev1.BlueprintConfigMap{
				"first":  {Namespaces: []string{"apps"}, Data: map[string]string{"a": "b"}},
				"second": {Namespaces: []string{"apps"}, Data: map[string]string{"a": "b"}},
			}
		})
		for _, name := range []string{"first", "second"} {
			s.cluster.Change(t, "ConfigMap", "apps", name, func(o *unstructured.Unstructured) { o.Object["immutable"] = true })
		}
		s.layer().ConfigMaps["first"].Data["a"] = "c"

		// When a plan runs
		document := s.plan(t)

		// Then only the ConfigMap with other data is created again
		expectChanges(t, document, "delete windsor ConfigMap apps/first recreate")
	})

	t.Run("ReportsASecretThatItCannotRead", func(t *testing.T) {
		// Given access rules that do not permit a read of Secrets
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		refuse(s, "", "secrets", forbidden)

		// When a plan runs
		document := s.plan(t)

		// Then the action of the Secret is unknown
		expectChanges(t, document, "unknown windsor Secret apps/db")
	})

	t.Run("ReportsAPreviousSecretThatItCannotRead", func(t *testing.T) {
		// Given a Secret that left the blueprint, and access rules that do not permit a read of Secrets
		s := newInstalled(t, func(s *setup) { s.secrets = []outcomev1.Secret{dbSecret()} })
		s.removeSecrets(t)
		s.input.PreviousSecrets = []outcomev1.ObjectName{{Namespace: "apps", Name: "db"}}
		refuse(s, "", "secrets", forbidden)

		// When a plan runs
		document := s.plan(t)

		// Then the action of the Secret is unknown
		expectChanges(t, document, "unknown windsor Secret apps/db")
	})

	t.Run("ReportsTheDeletesThatItCannotKnow", func(t *testing.T) {
		for name, test := range map[string]struct {
			change         func(*setup)
			status, reason string
		}{
			"SourceIsGit": {func(s *setup) {
				s.input.Blueprint.Sources[0] = outcomev1.BlueprintSource{
					Name: "core",
					URL:  "https://git.example.test/core",
					Ref:  &outcomev1.BlueprintReference{Tag: "v1"},
				}
			}, outcomev1.DeletesNotChecked, outcomev1.ReasonGitSource},
			"BuildFails": {func(s *setup) {
				s.push(t, map[string][]string{"other": {web}})
			}, outcomev1.DeletesUnknown, outcomev1.ReasonBuildFailed},
			"InventoryIsMissing": {func(s *setup) {
				s.cluster.Change(t, "Kustomization", fluxNamespace, "apps", func(o *unstructured.Unstructured) {
					unstructured.RemoveNestedField(o.Object, "status", "inventory")
				})
			}, outcomev1.DeletesUnknown, outcomev1.ReasonInventoryMissing},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a blueprint whose deletes windsor cannot calculate
				s := newInstalled(t)
				test.change(s)

				// When a plan runs
				document := s.plan(t)

				// Then the plan succeeds and gives the reason
				if d := layerOf(t, document, "apps").Deletes; d.Status != test.status || d.Reason != test.reason {
					t.Errorf("expected %s with %s, got %+v", test.status, test.reason, d)
				}
			})
		}
	})

	t.Run("WarnsAboutForce", func(t *testing.T) {
		// Given a Kustomization with force and a source that changes
		force := true
		s := newInstalled(t, func(s *setup) { s.layer().Force = &force })
		s.push(t, map[string][]string{"apps": {settings, web, strings.ReplaceAll(web, "web", "api")}})

		// When a plan runs
		document := s.plan(t)

		// Then the document and the output name the Kustomization
		if !layerOf(t, document, "apps").Force || !strings.Contains(s.out.String(), "because they use force: apps") {
			t.Errorf("expected a warning about force, got %s", s.out.String())
		}
	})

	t.Run("FailsWithTheClassOfTheFault", func(t *testing.T) {
		for name, test := range map[string]struct {
			change      func(*setup)
			class, text string
		}{
			"ClusterDoesNotAnswer": {func(s *setup) {
				s.cluster.URL = "http://127.0.0.1:1"
			}, outcomev1.ClassClusterUnavailable, "did not answer"},
			"ClusterIsNotReady": {func(s *setup) {
				refuse(s, "get", "", unavailable)
			}, outcomev1.ClassClusterUnavailable, "did not answer"},
			"ClusterForbidsARead": {func(s *setup) { refuse(s, "get", "kustomizations", forbidden) },
				outcomev1.ClassClusterForbidden, "does not permit windsor to read"},
			"ClusterFails": {func(s *setup) {
				refuse(s, "get", "", func(schema.GroupResource, string) error { return apierrors.NewInternalError(errAccess) })
			}, outcomev1.ClassInternal, "windsor cannot read"},
			"RegistryFails":  {func(s *setup) { s.registry.Answer(500) }, outcomev1.ClassRegistryUnavailable, "core"},
			"RegistryLimits": {func(s *setup) { s.registry.Answer(429) }, outcomev1.ClassRegistryUnavailable, "core"},
			"RegistryNeedsALogin": {func(s *setup) { s.registry.Protect("invented-password") },
				outcomev1.ClassRegistryDenied, "refused the pull of the source core"},
			"RegistryLoginIsMissing": {func(s *setup) { s.input.Blueprint.Sources[0].SecretName = "login" },
				outcomev1.ClassRegistryDenied, "system-gitops/login, which is not in the cluster"},
			"RegistryLoginIsNotValid": {func(s *setup) {
				s.input.Blueprint.Sources[0].SecretName = "login"
				s.cluster.Put(t, "v1", "Secret", fluxNamespace, "login",
					map[string]any{"data": map[string]any{".dockerconfigjson": "e30x"}})
			}, outcomev1.ClassRegistryDenied, "is not valid"},
			"ArtifactIsMissing": {func(s *setup) {
				s.input.Blueprint.Sources[0].Digest = "sha256:" + strings.Repeat("a", 64)
			}, outcomev1.ClassSourceNotFound, "core"},
			"ConfigMapBelongsToAPerson": {func(s *setup) {
				s.layer().ConfigMaps = map[string]outcomev1.BlueprintConfigMap{"shared": {Namespaces: []string{"apps"}}}
				s.cluster.Put(t, "v1", "ConfigMap", "apps", "shared", nil)
			}, outcomev1.ClassInputInvalid, "windsor did not create it"},
			"InputIsNotValid": {func(s *setup) {
				s.input.Blueprint.Sources[0].Digest = ""
			}, outcomev1.ClassInputInvalid, "has no digest"},
			"RunStops": {func(s *setup) {
				ctx, cancel := context.WithCancel(s.ctx)
				cancel()
				s.ctx = ctx
			}, outcomev1.ClassStopped, "stop"},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a fault
				s := newSetup(t)
				test.change(s)

				// When a plan runs
				document, err := s.tryPlan(t)

				// Then it fails with the class and has no part of a plan
				expectFailure(t, document, err, test.class, test.text)
				if document.PlanDigest != "" || document.Changes != nil || document.Counts != nil ||
					document.ClusterChanged != nil {
					t.Errorf("expected no part of a plan, got %+v", document)
				}
				if !strings.Contains(s.out.String(), "windsor: "+test.class+": ") {
					t.Errorf("expected the class in the output, got %s", s.out.String())
				}
			})
		}
	})

	t.Run("PullsWithTheLoginOfTheSource", func(t *testing.T) {
		// Given a registry with a password and a Secret in the cluster that has it
		s := newSetup(t)
		s.registry.Protect("invented-password")
		s.input.Blueprint.Sources[0].SecretName = "login"
		login := `{"auths":{"` + s.registry.Host + `":{"username":"windsor","password":"invented-password"}}}`
		s.cluster.Put(t, "v1", "Secret", fluxNamespace, "login", map[string]any{"data": map[string]any{
			".dockerconfigjson": base64.StdEncoding.EncodeToString([]byte(login)),
		}})

		// When a plan runs
		document := s.plan(t)

		// Then the pull succeeds
		if document.Counts.Create != 2 || s.registry.Pulls() == 0 {
			t.Errorf("expected two creates and a pull, got %+v", document.Counts)
		}
	})
}

func TestPlan_OutcomeFile(t *testing.T) {
	t.Run("ReplacesAnOldFileWithAPrivateOne", func(t *testing.T) {
		// Given an old outcome file that all users can read
		s := newSetup(t)
		if err := os.WriteFile(s.path("plan.json"), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}

		// When a plan runs
		s.plan(t)

		// Then only the owner can read the new file
		info, err := os.Stat(s.path("plan.json"))
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
			t.Errorf("expected the mode 0600, got %v (%v)", info, err)
		}
	})

	t.Run("FailsWithoutADocument", func(t *testing.T) {
		for name, test := range map[string]struct{ outcome, text string }{
			"PathIsAFolder":       {"input", "is not a file"},
			"FileIsTheInput":      {"input/input.json", "is also an input of the run"},
			"FileIsTheKubeconfig": {"input/kubeconfig", "is also an input of the run"},
			"FolderIsMissing":     {"absent/plan.json", "windsor cannot"},
			"ParentIsNotAFolder":  {"input/input.json/plan.json", "windsor cannot"},
		} {
			t.Run(name, func(t *testing.T) {
				// Given an outcome path that windsor cannot use
				s := newSetup(t)
				s.write(t)

				// When a plan runs
				err := directory.Plan(s.ctx, directory.Options{Dir: s.path("input"), OutcomeFile: s.path(test.outcome)})

				// Then it fails and keeps the input
				if err == nil || !strings.Contains(err.Error(), test.text) {
					t.Errorf("expected an error with %q, got %v", test.text, err)
				}
				if _, err := os.Stat(s.path("input/input.json")); err != nil {
					t.Errorf("expected the input file, got %v", err)
				}
			})
		}
	})
}
