// The exported_helpers_test file tests the helpers that a caller uses without a manager.

package kubernetes_test

import (
	"context"
	"testing"

	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestNewWorkloadRoller(t *testing.T) {
	t.Run("RollsAWorkloadThatUsesTheConfigMap", func(t *testing.T) {
		// Given a Deployment that uses the ConfigMap settings
		patched := []string{}
		cluster := client.NewMockKubernetesClient()
		cluster.ListResourcesFunc = func(
			gvr schema.GroupVersionResource, _ string,
		) (*unstructured.UnstructuredList, error) {
			if gvr.Resource != "deployments" {
				return &unstructured.UnstructuredList{}, nil
			}
			return &unstructured.UnstructuredList{Items: []unstructured.Unstructured{{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "web", "namespace": "apps"},
				"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
					"volumes": []any{map[string]any{
						"name": "v", "configMap": map[string]any{"name": "settings"},
					}},
				}}},
			}}}}, nil
		}
		cluster.PatchResourceFunc = func(
			_ context.Context, gvr schema.GroupVersionResource, namespace, name string,
			_ types.PatchType, _ []byte, _ metav1.PatchOptions,
		) (*unstructured.Unstructured, error) {
			patched = append(patched, gvr.Resource+"/"+namespace+"/"+name)
			return &unstructured.Unstructured{}, nil
		}

		// When the roller rolls the workloads of the ConfigMap
		err := kubernetes.NewWorkloadRoller(cluster).
			RollWorkloadsForConfigMap(context.Background(), "apps", "settings", "digest")

		// Then the Deployment gets one patch
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(patched) != 1 || patched[0] != "deployments/apps/web" {
			t.Errorf("expected one patch of the Deployment, got %v", patched)
		}
	})

	t.Run("PanicsWithoutAClient", func(t *testing.T) {
		// Given no client
		defer func() {
			if recover() == nil {
				t.Error("expected a panic, got none")
			}
		}()

		// When a roller is made
		roller := kubernetes.NewWorkloadRoller(nil)

		// Then the call does not return
		t.Errorf("expected no roller, got %v", roller)
	})
}

func TestDecodeInventoryID(t *testing.T) {
	cases := map[string]struct {
		id       string
		expected kubernetes.InventoryEntry
		valid    bool
	}{
		"NamespacedObject": {
			"apps_web_apps_Deployment",
			kubernetes.InventoryEntry{Group: "apps", Kind: "Deployment", Namespace: "apps", Name: "web"}, true,
		},
		"ClusterObject": {"_apps__Namespace", kubernetes.InventoryEntry{Kind: "Namespace", Name: "apps"}, true},
		"NameWithAColon": {
			"_system__reader_rbac.authorization.k8s.io_ClusterRole",
			kubernetes.InventoryEntry{
				Group: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "system:reader",
			}, true,
		},
		"TooFewFields": {"apps_web", kubernetes.InventoryEntry{}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// Given an ID from a Flux inventory
			id := c.id

			// When the ID is decoded
			entry, ok := kubernetes.DecodeInventoryID(id)

			// Then the entry has each field of the ID
			if ok != c.valid || entry != c.expected {
				t.Errorf("expected %+v %t, got %+v %t", c.expected, c.valid, entry, ok)
			}
		})
	}
}

func TestSecretTypeAndData(t *testing.T) {
	cases := map[string]struct {
		data       map[string]string
		secretType string
		keys       []string
	}{
		"PlainData":   {map[string]string{"a": "invented"}, "Opaque", []string{"a"}},
		"DockerLogin": {map[string]string{".dockerconfigjson": "{}"}, "kubernetes.io/dockerconfigjson", []string{".dockerconfigjson"}},
		"DockerUserAndPassword": {
			map[string]string{"docker-username": "u", "docker-password": "invented"},
			"kubernetes.io/dockerconfigjson", []string{".dockerconfigjson"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// Given the data of a Secret
			data := c.data

			// When windsor finds its type
			secretType, stored, err := kubernetes.SecretTypeAndData(data)

			// Then the type and the keys are the ones that Kubernetes needs
			if err != nil || secretType != c.secretType || len(stored) != len(c.keys) {
				t.Fatalf("expected %s with %v, got %s with %d keys: %v", c.secretType, c.keys, secretType, len(stored), err)
			}
			for _, key := range c.keys {
				if stored[key] == "" {
					t.Errorf("expected the key %s", key)
				}
			}
		})
	}
}

func TestDataDigest(t *testing.T) {
	t.Run("ChangesOnlyWithTheData", func(t *testing.T) {
		// Given two maps with the same characters in other fields
		first, second := map[string]string{"ab": "c"}, map[string]string{"a": "bc"}

		// When windsor makes the digests
		a, b, again := kubernetes.DataDigest(first), kubernetes.DataDigest(second), kubernetes.DataDigest(map[string]string{"ab": "c"})

		// Then equal data has one digest and other data has another
		if a != again || a == b {
			t.Errorf("expected %s to equal %s and to differ from %s", a, again, b)
		}
	})
}
