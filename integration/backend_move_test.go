//go:build integration
// +build integration

package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Test Setup
// =============================================================================

// stateBucket is the bucket name that the tests use on both fake object stores.
const stateBucket = "state"

// objectStore is a fake S3 and GCS server on localhost. Both APIs share the objects map, with the
// API name as the first part of the key. onWrite changes the body that a write stores.
type objectStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	onWrite func(key string, body []byte) []byte
}

// moveProject is a copy of the backend-move fixture with the env that points terraform at the store.
type moveProject struct {
	dir   string
	env   []string
	store *objectStore
}

// newMoveProject copies the fixture, starts the store, and applies network on the from backend.
func newMoveProject(t *testing.T, from string) *moveProject {
	t.Helper()
	store := &objectStore{objects: map[string][]byte{}}
	server := httptest.NewServer(store)
	t.Cleanup(server.Close)
	dir, env := helpers.CopyFixtureOnly(t, "backend-move")
	helpers.MarkAsGitRepo(t, dir)
	env = append(env,
		"WINDSOR_CONTEXT=local",
		"AWS_ACCESS_KEY_ID=test", "AWS_SECRET_ACCESS_KEY=test", "AWS_SESSION_TOKEN=", "AWS_PROFILE=",
		"AWS_ENDPOINT_URL_S3="+server.URL,
		"GOOGLE_OAUTH_ACCESS_TOKEN=test", "GOOGLE_BACKEND_STORAGE_CUSTOM_ENDPOINT="+server.URL+"/storage/v1/",
	)
	p := &moveProject{dir: dir, env: env, store: store}
	if _, stderr, err := p.run("init", "local", "--backend", from); err != nil {
		t.Fatalf("init: %v\nstderr: %s", err, stderr)
	}
	p.setBackend(t, from)
	if out, err := p.output("apply", "terraform", "network"); err != nil {
		t.Fatalf("apply network on %s: %v\n%s", from, err, out)
	}
	return p
}

// newInterruptedMove returns a project with the state of network on s3 and a move to gcs that stopped
// after terraform changed the backend pointer. It also returns the ID of the network resource.
func newInterruptedMove(t *testing.T) (*moveProject, string) {
	t.Helper()
	p := newMoveProject(t, "s3")
	dataDir := filepath.Join(p.dir, ".windsor", "contexts", "local", ".terraform", "network")
	pointer := filepath.Join(dataDir, "terraform.tfstate")
	if err := os.MkdirAll(filepath.Join(dataDir, "windsor-held"), 0o755); err != nil {
		t.Fatalf("hold the pointer: %v", err)
	}
	if err := os.Rename(pointer, filepath.Join(dataDir, "windsor-held", "terraform.tfstate")); err != nil {
		t.Fatalf("hold the pointer: %v", err)
	}
	if err := os.WriteFile(pointer, []byte(`{"version":3,"backend":{"type":"gcs","config":{"bucket":"state","prefix":"network"}}}`), 0o600); err != nil {
		t.Fatalf("write the pointer: %v", err)
	}
	p.setBackend(t, "gcs")
	return p, p.resourceID(t, "s3", "network")
}

// run runs the CLI in the project.
func (p *moveProject) run(args ...string) ([]byte, []byte, error) {
	return helpers.RunCLI(p.dir, args, p.env)
}

// applyTerraform runs windsor apply and returns an error when the terraform part fails. The context
// has no cluster, so the kustomize part that follows always fails.
func (p *moveProject) applyTerraform() (string, error) {
	out, err := p.output("apply")
	if err != nil && strings.Contains(out, "error applying kustomize") {
		return out, nil
	}
	return out, err
}

// output runs the CLI in the project and returns stdout and stderr as one string.
func (p *moveProject) output(args ...string) (string, error) {
	stdout, stderr, err := p.run(args...)
	return string(stdout) + string(stderr), err
}

// setBackend writes the values file of the context with backendType and the settings of both stores.
func (p *moveProject) setBackend(t *testing.T, backendType string) {
	t.Helper()
	values := fmt.Sprintf(`terraform:
  backend:
    type: %s
    s3:
      bucket: %s
      region: us-east-1
      use_path_style: true
      skip_credentials_validation: true
      skip_metadata_api_check: true
      skip_region_validation: true
      skip_requesting_account_id: true
      skip_s3_checksum: true
    gcs:
      bucket: %s
`, backendType, stateBucket, stateBucket)
	if err := os.WriteFile(filepath.Join(p.dir, "contexts", "local", "values.yaml"), []byte(values), 0o644); err != nil {
		t.Fatalf("write values: %v", err)
	}
}

// localStatePath returns the path of the local state file of a component.
func (p *moveProject) localStatePath(component string) string {
	return filepath.Join(p.dir, ".windsor", "contexts", "local", ".tfstate", component, "terraform.tfstate")
}

// resourceID returns the ID of the terraform_data resource in the state of a component in a backend,
// or "" when that backend holds no state for it.
func (p *moveProject) resourceID(t *testing.T, backendType, component string) string {
	t.Helper()
	var data []byte
	if backendType == "local" {
		data, _ = os.ReadFile(p.localStatePath(component))
	} else {
		data = p.store.find(backendType, component)
	}
	if len(data) == 0 {
		return ""
	}
	var state struct {
		Resources []struct {
			Instances []struct {
				Attributes struct {
					ID string `json:"id"`
				} `json:"attributes"`
			} `json:"instances"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("parse the %s state of %s: %v", backendType, component, err)
	}
	if len(state.Resources) == 0 {
		return ""
	}
	return state.Resources[0].Instances[0].Attributes.ID
}

// =============================================================================
// Test Helpers
// =============================================================================

// find returns the state object of a component in one API of the store.
func (s *objectStore) find(api, component string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, body := range s.objects {
		if strings.HasPrefix(key, api+"/") && strings.Contains(key, "/"+component) && strings.HasSuffix(key, "state") {
			return body
		}
	}
	return nil
}

// failWrites sets the function that changes the body of each write. nil stores each body as it is.
func (s *objectStore) failWrites(fn func(key string, body []byte) []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onWrite = fn
}

// put stores body at key. It stores nothing when onWrite returns nil.
func (s *objectStore) put(key string, body []byte) {
	if s.onWrite != nil {
		if body = s.onWrite(key, body); body == nil {
			return
		}
	}
	s.objects[key] = body
}

// ServeHTTP sends a request to the GCS or the S3 handler by its path.
func (s *objectStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		s.serveGCS(w, r)
		return
	}
	s.serveS3(w, r)
}

// serveS3 handles the path-style S3 requests that the s3 backend sends.
func (s *objectStore) serveS3(w http.ResponseWriter, r *http.Request) {
	object := strings.TrimPrefix(r.URL.Path, "/"+stateBucket)
	if object == "" || object == "/" {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><ListBucketResult><Name>%s</Name><KeyCount>0</KeyCount><IsTruncated>false</IsTruncated></ListBucketResult>`, stateBucket)
		return
	}
	key := "s3" + object
	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		s.put(key, body)
	case http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		body, ok := s.objects[key]
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			if r.Method != http.MethodHead {
				fmt.Fprint(w, `<?xml version="1.0"?><Error><Code>NoSuchKey</Code><Message>none</Message></Error>`)
			}
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}
}

// serveGCS handles the requests that the gcs backend sends. The client uses the JSON API, except that
// it downloads an object from /<bucket>/<object>.
func (s *objectStore) serveGCS(w http.ResponseWriter, r *http.Request) {
	if object, ok := strings.CutPrefix(r.URL.Path, "/"+stateBucket+"/"); ok {
		body, found := s.objects["gcs/"+object]
		if !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("X-Goog-Generation", "1")
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, object, _ := strings.Cut(r.URL.EscapedPath(), "/b/"+stateBucket+"/o")
	object, _ = url.PathUnescape(strings.TrimPrefix(object, "/"))
	switch {
	case r.Method == http.MethodPost:
		name, body := readGCSUpload(r)
		s.put("gcs/"+name, body)
		fmt.Fprintf(w, `{"kind":"storage#object","bucket":%q,"name":%q,"generation":"1","size":"%d"}`, stateBucket, name, len(body))
	case object == "":
		fmt.Fprint(w, `{"kind":"storage#objects","items":[]}`)
	case r.Method == http.MethodDelete:
		delete(s.objects, "gcs/"+object)
		w.WriteHeader(http.StatusNoContent)
	default:
		body, ok := s.objects["gcs/"+object]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":404,"message":"No such object"}}`)
			return
		}
		fmt.Fprintf(w, `{"kind":"storage#object","bucket":%q,"name":%q,"generation":"1","size":"%d"}`, stateBucket, object, len(body))
	}
}

// readGCSUpload returns the object name and the content of a multipart upload.
func readGCSUpload(r *http.Request) (string, []byte) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return "", nil
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	var meta struct {
		Name string `json:"name"`
	}
	if part, err := reader.NextPart(); err == nil {
		_ = json.NewDecoder(part).Decode(&meta)
	}
	var body []byte
	if part, err := reader.NextPart(); err == nil {
		body, _ = io.ReadAll(part)
	}
	return meta.Name, body
}

// =============================================================================
// Integration Tests
// =============================================================================

// TestBackendMove_KeepsTheStateAfterAPlan verifies that a plan of a component that reads the outputs
// of a component with a pending move does not repoint it, and that the next apply moves its state.
func TestBackendMove_KeepsTheStateAfterAPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ from, to string }{{"local", "s3"}, {"s3", "gcs"}, {"gcs", "s3"}} {
		t.Run(tc.from+"To"+tc.to, func(t *testing.T) {
			t.Parallel()
			p := newMoveProject(t, tc.from)
			id := p.resourceID(t, tc.from, "network")
			if id == "" {
				t.Fatalf("expected %s state of network, got none", tc.from)
			}
			p.setBackend(t, tc.to)

			out, err := p.output("plan", "terraform", "app")
			if err != nil {
				t.Fatalf("plan: %v\n%s", err, out)
			}
			if !strings.Contains(out, id) {
				t.Errorf("expected the plan to read the network ID %s, got:\n%s", id, out)
			}
			if out, err := p.applyTerraform(); err != nil {
				t.Fatalf("apply: %v\n%s", err, out)
			}
			if got := p.resourceID(t, tc.to, "network"); got != id {
				t.Errorf("expected apply to keep resource %s, got %s", id, got)
			}
		})
	}
}

// TestBackendMove_StopsApplyUntilTheCopyMatches verifies that apply stops when the destination does
// not hold the full state after a move, that a second apply stops too, and that the next apply moves
// the state after the destination works again.
func TestBackendMove_StopsApplyUntilTheCopyMatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ from, to string }{{"local", "s3"}, {"s3", "gcs"}} {
		t.Run(tc.from+"To"+tc.to, func(t *testing.T) {
			t.Parallel()
			p := newMoveProject(t, tc.from)
			id := p.resourceID(t, tc.from, "network")
			p.setBackend(t, tc.to)
			p.store.failWrites(func(key string, body []byte) []byte {
				if strings.HasSuffix(key, "state") {
					return nil
				}
				return body
			})

			for run := 1; run <= 2; run++ {
				if out, err := p.applyTerraform(); err == nil {
					t.Fatalf("expected apply %d to stop, got:\n%s", run, out)
				}
				if got := p.resourceID(t, tc.from, "network"); got != id {
					t.Fatalf("expected the %s state to keep resource %s, got %q", tc.from, id, got)
				}
			}

			p.store.failWrites(nil)
			if out, err := p.applyTerraform(); err != nil {
				t.Fatalf("apply after the repair: %v\n%s", err, out)
			}
			if got := p.resourceID(t, tc.to, "network"); got != id {
				t.Errorf("expected apply to keep resource %s, got %q", id, got)
			}
		})
	}
}

// TestBackendMove_ResumesAfterAnInterruption verifies that apply moves the state again after the
// process died between the change of the backend pointer and the check of the copy. Before that apply,
// outputs come from the old backend and a destroy stops.
func TestBackendMove_ResumesAfterAnInterruption(t *testing.T) {
	t.Parallel()

	// Given state on s3, and a pointer that already names gcs, which holds nothing
	p, id := newInterruptedMove(t)

	// When the hook env for app is read
	app := *p
	app.dir = filepath.Join(p.dir, "terraform", "app")
	out, err := app.output("env")

	// Then it has the output from s3, and the pointers stay
	if err != nil || !strings.Contains(out, id) {
		t.Errorf("expected the env to hold the network ID %s, got %v\n%s", id, err, out)
	}

	// And when network is destroyed, it stops and s3 keeps the resource
	out, err = p.output("destroy", "terraform", "network", "--confirm=network")
	if err == nil || !strings.Contains(out, "did not finish") {
		t.Errorf("expected destroy to stop, got %v\n%s", err, out)
	}
	if got := p.resourceID(t, "s3", "network"); got != id {
		t.Errorf("expected s3 to keep resource %s, got %q", id, got)
	}

	// And when apply runs
	if out, err := p.applyTerraform(); err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}

	// Then gcs holds the same resource
	if got := p.resourceID(t, "gcs", "network"); got != id {
		t.Errorf("expected apply to keep resource %s, got %q", id, got)
	}
}
