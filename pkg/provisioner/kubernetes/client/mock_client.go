// Package client provides Kubernetes client functionality for resource operations.
// It implements server-side apply patterns for managing Kubernetes resources
// and provides a clean interface for Kubernetes resource management.

package client

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
)

// =============================================================================
// Types
// =============================================================================

// MockKubernetesClient is a mock implementation of KubernetesClient interface for testing
type MockKubernetesClient struct {
	GetResourceFunc          func(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error)
	ListResourcesFunc        func(gvr schema.GroupVersionResource, namespace string) (*unstructured.UnstructuredList, error)
	ListResourcesByLabelFunc func(gvr schema.GroupVersionResource, namespace, labelSelector string) (*unstructured.UnstructuredList, error)
	WatchResourcesFunc       func(ctx context.Context, gvr schema.GroupVersionResource, namespace, resourceVersion string) (watch.Interface, error)
	ApplyResourceFunc        func(gvr schema.GroupVersionResource, obj *unstructured.Unstructured, opts metav1.ApplyOptions) (*unstructured.Unstructured, error)
	CreateResourceFunc       func(gvr schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error)
	DeleteResourceFunc       func(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error
	ResourceForFunc          func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error)
	IsNamespacedFunc         func(gvk schema.GroupVersionKind) (bool, error)
	PatchResourceFunc        func(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error)
	CheckHealthFunc          func(ctx context.Context, endpoint string) error
	GetNodeReadyStatusFunc   func(ctx context.Context, nodeNames []string) (map[string]bool, error)
	IsVerboseFunc            func() bool
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockKubernetesClient creates a new MockKubernetesClient
func NewMockKubernetesClient() *MockKubernetesClient {
	return &MockKubernetesClient{}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetResource implements KubernetesClient interface
func (m *MockKubernetesClient) GetResource(gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	if m.GetResourceFunc != nil {
		return m.GetResourceFunc(gvr, namespace, name)
	}
	return nil, nil
}

// ListResources implements KubernetesClient interface
func (m *MockKubernetesClient) ListResources(gvr schema.GroupVersionResource, namespace string) (*unstructured.UnstructuredList, error) {
	if m.ListResourcesFunc != nil {
		return m.ListResourcesFunc(gvr, namespace)
	}
	return &unstructured.UnstructuredList{}, nil
}

// ListResourcesByLabel implements KubernetesClient interface
func (m *MockKubernetesClient) ListResourcesByLabel(gvr schema.GroupVersionResource, namespace, labelSelector string) (*unstructured.UnstructuredList, error) {
	if m.ListResourcesByLabelFunc != nil {
		return m.ListResourcesByLabelFunc(gvr, namespace, labelSelector)
	}
	return &unstructured.UnstructuredList{}, nil
}

// WatchResources implements KubernetesClient interface. Without WatchResourcesFunc it returns a closed watch.
func (m *MockKubernetesClient) WatchResources(ctx context.Context, gvr schema.GroupVersionResource, namespace, resourceVersion string) (watch.Interface, error) {
	if m.WatchResourcesFunc != nil {
		return m.WatchResourcesFunc(ctx, gvr, namespace, resourceVersion)
	}
	return watch.NewEmptyWatch(), nil
}

// ApplyResource implements KubernetesClient interface
func (m *MockKubernetesClient) ApplyResource(gvr schema.GroupVersionResource, obj *unstructured.Unstructured, opts metav1.ApplyOptions) (*unstructured.Unstructured, error) {
	if m.ApplyResourceFunc != nil {
		return m.ApplyResourceFunc(gvr, obj, opts)
	}
	return obj, nil
}

// CreateResource implements KubernetesClient interface
func (m *MockKubernetesClient) CreateResource(gvr schema.GroupVersionResource, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if m.CreateResourceFunc != nil {
		return m.CreateResourceFunc(gvr, obj)
	}
	return obj, nil
}

// DeleteResource implements KubernetesClient interface
func (m *MockKubernetesClient) DeleteResource(gvr schema.GroupVersionResource, namespace, name string, opts metav1.DeleteOptions) error {
	if m.DeleteResourceFunc != nil {
		return m.DeleteResourceFunc(gvr, namespace, name, opts)
	}
	return nil
}

// ResourceFor implements KubernetesClient interface
func (m *MockKubernetesClient) ResourceFor(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
	if m.ResourceForFunc != nil {
		return m.ResourceForFunc(gvk)
	}
	return schema.GroupVersionResource{}, nil
}

// IsNamespaced implements KubernetesClient interface. Defaults to true (namespaced) when
// IsNamespacedFunc is unset, matching every existing owner-walk test's implicit assumption.
func (m *MockKubernetesClient) IsNamespaced(gvk schema.GroupVersionKind) (bool, error) {
	if m.IsNamespacedFunc != nil {
		return m.IsNamespacedFunc(gvk)
	}
	return true, nil
}

// PatchResource implements KubernetesClient interface
func (m *MockKubernetesClient) PatchResource(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions) (*unstructured.Unstructured, error) {
	if m.PatchResourceFunc != nil {
		return m.PatchResourceFunc(ctx, gvr, namespace, name, pt, data, opts)
	}
	return nil, nil
}

// CheckHealth implements KubernetesClient interface
func (m *MockKubernetesClient) CheckHealth(ctx context.Context, endpoint string) error {
	if m.CheckHealthFunc != nil {
		return m.CheckHealthFunc(ctx, endpoint)
	}
	return nil
}

// GetNodeReadyStatus implements KubernetesClient interface
func (m *MockKubernetesClient) GetNodeReadyStatus(ctx context.Context, nodeNames []string) (map[string]bool, error) {
	if m.GetNodeReadyStatusFunc != nil {
		return m.GetNodeReadyStatusFunc(ctx, nodeNames)
	}
	return make(map[string]bool), nil
}

// IsVerbose implements KubernetesClient interface
func (m *MockKubernetesClient) IsVerbose() bool {
	if m.IsVerboseFunc != nil {
		return m.IsVerboseFunc()
	}
	return false
}
