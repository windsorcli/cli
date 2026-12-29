//go:build integration
// +build integration

package integration

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

// startRunServer serves the Run prod-7k2fd with the phase, and counts the writes. It returns the
// directory and the environment of a fixture whose kubeconfig points at the server.
func startRunServer(t *testing.T, phase string) (string, []string, *atomic.Int32) {
	t.Helper()
	dir, env := helpers.PrepareFixture(t, "default")
	writes := &atomic.Int32{}
	run := `{"apiVersion":"windsorcli.dev/v1alpha1","kind":"Run",
	  "metadata":{"name":"prod-7k2fd","namespace":"system-gitops"},
	  "status":{"phase":"` + phase + `","planDigest":"sha256:abc","holds":[{"reason":"DeleteNotShown",
	    "object":{"kind":"PersistentVolumeClaim","namespace":"system-db","name":"postgres-1"}}]}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		if !strings.HasSuffix(r.URL.Path, "/runs/prod-7k2fd") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"NotFound","code":404,"message":"not found"}`))
			return
		}
		_, _ = w.Write([]byte(run))
	}))
	t.Cleanup(server.Close)
	kubeconfig := helpers.WriteStaleKubeconfig(t, dir, "default")
	content, err := os.ReadFile(kubeconfig)
	if err != nil {
		t.Fatalf("read kubeconfig: %v", err)
	}
	if err := os.WriteFile(kubeconfig, []byte(strings.Replace(string(content), "https://127.0.0.1:1", server.URL, 1)), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
	return dir, append(env, "WINDSOR_CONTEXT=default", "KUBECONFIG="+kubeconfig), writes
}

func TestApprove_RunThatIsNotHeldSucceeds(t *testing.T) {
	t.Parallel()
	dir, env, writes := startRunServer(t, "Applied")

	_, stderr, err := helpers.RunCLI(dir, []string{"approve", "prod-7k2fd"}, env)

	if err != nil {
		t.Fatalf("approve: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(stderr), "is not held") || writes.Load() != 0 {
		t.Errorf("writes %d, stderr: %s", writes.Load(), stderr)
	}
}

func TestApprove_HeldRunWithoutATerminalShowsTheHoldsAndFails(t *testing.T) {
	t.Parallel()
	dir, env, writes := startRunServer(t, "Held")

	_, stderr, err := helpers.RunCLI(dir, []string{"approve", "prod-7k2fd"}, env)

	if err == nil {
		t.Fatalf("expected an error, stderr: %s", stderr)
	}
	for _, want := range []string{"PersistentVolumeClaim/postgres-1", "windsor approve prod-7k2fd"} {
		if !strings.Contains(string(stderr), want) {
			t.Errorf("expected %q in: %s", want, stderr)
		}
	}
	if writes.Load() != 0 {
		t.Errorf("expected no write, got %d", writes.Load())
	}
}

func TestApprove_RunThatDoesNotExistFails(t *testing.T) {
	t.Parallel()
	dir, env, _ := startRunServer(t, "Held")

	_, stderr, err := helpers.RunCLI(dir, []string{"approve", "prod-zzzzz"}, env)

	if err == nil || !strings.Contains(string(stderr), "not found") {
		t.Errorf("err %v, stderr: %s", err, stderr)
	}
}

func TestApprove_WithoutARunNameFails(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "default")

	_, stderr, err := helpers.RunCLI(dir, []string{"approve"}, env)

	if err == nil {
		t.Errorf("expected an error, stderr: %s", stderr)
	}
}
