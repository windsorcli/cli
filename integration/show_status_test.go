//go:build integration
// +build integration

package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/windsorcli/cli/integration/helpers"
)

func TestShowStatus_NamesTheBrokenComponentAndTheOneThatWaits(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "facet-tiers")
	list := `{"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"KustomizationList","items":[
	  {"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"Kustomization",
	   "metadata":{"name":"cert-manager-install","namespace":"system-gitops"},
	   "status":{"conditions":[{"type":"Ready","status":"False","reason":"HealthCheckFailed","message":"timeout"}]}},
	  {"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"Kustomization",
	   "metadata":{"name":"dns","namespace":"system-gitops"},
	   "spec":{"dependsOn":[{"name":"cert-manager-install"}]},
	   "status":{"conditions":[{"type":"Ready","status":"False","reason":"DependencyNotReady"}]}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(list))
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
	env = append(env, "WINDSOR_CONTEXT=default", "KUBECONFIG="+kubeconfig)

	stdout, stderr, err := helpers.RunCLI(dir, []string{"show", "status", "--json"}, env)
	if err != nil {
		t.Fatalf("show status --json: %v\nstderr: %s", err, stderr)
	}
	var result struct {
		Components []struct {
			Name    string `json:"name"`
			Ready   bool   `json:"ready"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"components"`
	}
	if err := json.Unmarshal(stdout, &result); err != nil {
		t.Fatalf("parse JSON: %v\nstdout: %s", err, stdout)
	}
	reasons := map[string]string{}
	for _, c := range result.Components {
		reasons[c.Name] = c.Reason + " " + c.Message
	}
	if reasons["cert-manager-install"] != "HealthCheckFailed timeout" {
		t.Errorf("cert-manager-install = %q, stdout: %s", reasons["cert-manager-install"], stdout)
	}
	if reasons["dns"] != "DependencyNotReady Waits for cert-manager-install." {
		t.Errorf("dns = %q, stdout: %s", reasons["dns"], stdout)
	}
}

func TestShowStatus_UnreachableClusterFails(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "facet-tiers")
	env = append(env, "WINDSOR_CONTEXT=default", "KUBECONFIG="+helpers.WriteStaleKubeconfig(t, dir, "default"))

	start := time.Now()
	stdout, stderr, err := helpers.RunCLI(dir, []string{"show", "status"}, env)

	if err == nil {
		t.Fatalf("expected an error, stdout: %s", stdout)
	}
	if !strings.Contains(string(stderr), "cannot read the cluster") {
		t.Errorf("expected a clear error, got: %s", stderr)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("expected the command to fail within 15 s, took %v", elapsed)
	}
}
