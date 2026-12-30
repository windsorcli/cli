package artifact_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestArtifactBuilder_HeadDigest(t *testing.T) {
	builderWithMirror := func(t *testing.T, upstream, mirror string) *artifact.ArtifactBuilder {
		t.Helper()
		mocks := setupArtifactMocks(t)
		if mirror != "" {
			configHandler := config.NewMockConfigHandler()
			configHandler.GetHeaderFunc = func() *cliconfig.Context {
				endpoint := "http://" + mirror
				return &cliconfig.Context{Registries: map[string]cliconfig.Registry{upstream: {Endpoint: &endpoint}}}
			}
			mocks.Runtime.ConfigHandler = configHandler
		}
		return artifact.NewArtifactBuilder(mocks.Runtime)
	}
	startServer := func(t *testing.T, handler http.Handler) string {
		t.Helper()
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return strings.TrimPrefix(server.URL, "http://")
	}
	pushImage := func(t *testing.T, ref string) string {
		t.Helper()
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := name.ParseReference(ref)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(parsed, img); err != nil {
			t.Fatal(err)
		}
		digest, err := img.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return digest.String()
	}

	t.Run("ReadsTheMirrorAndNotTheUpstreamRegistry", func(t *testing.T) {
		// Given an upstream registry with a mirror that holds the tag
		var upstreamRequests atomic.Int32
		upstream := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upstreamRequests.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		mirror := startServer(t, registry.New())
		want := pushImage(t, mirror+"/example/app:1.0.0")

		// When the digest of the upstream reference is read
		got, err := builderWithMirror(t, upstream, mirror).HeadDigest(context.Background(), upstream+"/example/app:1.0.0")

		// Then it is the digest from the mirror, with no upstream request
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if got != want {
			t.Errorf("expected %s, got %s", want, got)
		}
		if n := upstreamRequests.Load(); n != 0 {
			t.Errorf("expected no upstream request, got %d", n)
		}
	})

	t.Run("RetriesWithoutCredentialsAfterAnAuthenticationError", func(t *testing.T) {
		// Given a registry that rejects the first manifest request
		inner := registry.New()
		var reject atomic.Bool
		host := startServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/manifests/") && reject.CompareAndSwap(true, false) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			inner.ServeHTTP(w, r)
		}))
		want := pushImage(t, host+"/example/app:1.0.0")
		reject.Store(true)

		// When the digest is read
		got, err := builderWithMirror(t, "", "").HeadDigest(context.Background(), host+"/example/app:1.0.0")

		// Then the second request returns the digest
		if err != nil || got != want {
			t.Errorf("expected %s, got %s and %v", want, got, err)
		}
		if reject.Load() {
			t.Error("expected the registry to reject one request")
		}
	})

	t.Run("StopsWhenTheContextEnds", func(t *testing.T) {
		// Given a context that has ended
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		host := startServer(t, registry.New())

		// When the digest is read
		_, err := builderWithMirror(t, "", "").HeadDigest(ctx, host+"/example/app:1.0.0")

		// Then the lookup returns the context error
		if !errors.Is(err, context.Canceled) {
			t.Errorf("expected context.Canceled, got %v", err)
		}
	})

	t.Run("ReturnsErrorForAnInvalidReference", func(t *testing.T) {
		// When the digest of an invalid reference is read
		_, err := builderWithMirror(t, "", "").HeadDigest(context.Background(), "UPPER CASE")

		// Then the error names the reference
		if err == nil || !strings.Contains(err.Error(), "UPPER CASE") {
			t.Errorf("expected an error that names the reference, got %v", err)
		}
	})
}
