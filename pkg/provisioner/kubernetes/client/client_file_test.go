// The client_file_test file tests the client that connects with one kubeconfig file.

package client_test

import (
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/windsorcli/cli/pkg/provisioner/kubernetes/client"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// =============================================================================
// Test Setup
// =============================================================================

// serve starts an API server that counts its requests, and writes a kubeconfig for it.
func serve(t *testing.T) (kubeconfig string, requests chan string) {
	t.Helper()
	requests = make(chan string, 200)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"x"}}`))
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("invented-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	authority := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	kubeconfig = filepath.Join(dir, "kubeconfig")
	content := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: %q, certificate-authority-data: %q}}]
users: [{name: u, user: {tokenFile: %q}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`, server.URL, base64.StdEncoding.EncodeToString(authority), token)
	if err := os.WriteFile(kubeconfig, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return kubeconfig, requests
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestNewDynamicKubernetesClientForFile(t *testing.T) {
	widgets := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}

	t.Run("IgnoresKUBECONFIG", func(t *testing.T) {
		// Given a kubeconfig file, and KUBECONFIG with another server
		wanted, requests := serve(t)
		other, otherRequests := serve(t)
		t.Setenv("KUBECONFIG", other)

		// When the client for the file reads an object
		_, err := client.NewDynamicKubernetesClientForFile(wanted).GetResource(widgets, "", "x")

		// Then the request goes to the server of the file with the token of the token file
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(requests) != 1 || len(otherRequests) != 0 {
			t.Fatalf("expected one request to the server of the file, got %d and %d", len(requests), len(otherRequests))
		}
		if token := <-requests; token != "Bearer invented-token" {
			t.Errorf("expected the token of the file, got %q", token)
		}
	})

	t.Run("FailsWithoutTheFile", func(t *testing.T) {
		// Given KUBECONFIG with a server, and a path without a file
		other, requests := serve(t)
		t.Setenv("KUBECONFIG", other)

		// When the client for the path reads an object
		_, err := client.NewDynamicKubernetesClientForFile(filepath.Join(t.TempDir(), "absent")).
			GetResource(widgets, "", "x")

		// Then the read fails and no server gets a request
		if err == nil || len(requests) != 0 {
			t.Errorf("expected an error and no request, got %v and %d requests", err, len(requests))
		}
	})

	t.Run("DoesNotSlowDownAnApply", func(t *testing.T) {
		// Given a client for a file
		kubeconfig, _ := serve(t)
		subject := client.NewDynamicKubernetesClientForFile(kubeconfig)
		start := time.Now()

		// When it sends as many requests as a small apply
		for range 60 {
			if _, err := subject.GetResource(widgets, "", "x"); err != nil {
				t.Fatal(err)
			}
		}

		// Then the client does not hold back the requests
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("expected less than 5 seconds, got %s", took)
		}
	})
}
