package blueprint

import (
	"errors"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/artifact"
)

// =============================================================================
// Test Private Methods
// =============================================================================

func TestOrderLoadersByDependency(t *testing.T) {
	t.Parallel()

	// newLoader builds a mock loader named `name` whose blueprint lists `deps` as sources.
	newLoader := func(name string, deps ...string) BlueprintLoader {
		sources := make([]blueprintv1alpha1.Source, 0, len(deps))
		for _, d := range deps {
			sources = append(sources, blueprintv1alpha1.Source{Name: d})
		}
		return &mockLoaderImpl{
			getSourceNameFunc: func() string { return name },
			getBlueprintFunc: func() *blueprintv1alpha1.Blueprint {
				return &blueprintv1alpha1.Blueprint{Sources: sources}
			},
		}
	}
	order := func(loaders []BlueprintLoader) []string {
		names := make(map[BlueprintLoader]string, len(loaders))
		for _, l := range loaders {
			names[l] = l.GetSourceName()
		}
		result := orderLoadersByDependency(loaders, names, "user")
		out := make([]string, len(result))
		for i, l := range result {
			out[i] = l.GetSourceName()
		}
		return out
	}

	t.Run("DependencyBeforeDependent", func(t *testing.T) {
		t.Parallel()

		// Given a chain where user lists core+consumer and consumer lists core
		core := newLoader("core")
		consumer := newLoader("consumer", "core")
		user := newLoader("user", "core", "consumer")

		// When ordering (input deliberately reversed to prove sorting, not input order)
		got := order([]BlueprintLoader{user, consumer, core})

		// Then dependencies come before dependents and user is last
		want := []string{"core", "consumer", "user"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("Expected %v, got %v", want, got)
		}
	})

	t.Run("IndependentSourcesAreDeterministicWithUserLast", func(t *testing.T) {
		t.Parallel()

		// Given independent sources and a user loader with no sources
		got := order([]BlueprintLoader{newLoader("zeta"), newLoader("user"), newLoader("alpha")})

		// Then independents sort alphabetically and user is forced last
		want := []string{"alpha", "zeta", "user"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("Expected %v, got %v", want, got)
		}
	})

	t.Run("ForcesUserLoaderLastByGivenName", func(t *testing.T) {
		t.Parallel()

		// Given a user loader whose name is not the literal "user"
		loaders := []BlueprintLoader{newLoader("zeta"), newLoader("overlay"), newLoader("alpha")}
		names := make(map[BlueprintLoader]string, len(loaders))
		for _, l := range loaders {
			names[l] = l.GetSourceName()
		}

		// When ordering with "overlay" declared as the user loader name
		result := orderLoadersByDependency(loaders, names, "overlay")
		got := make([]string, len(result))
		for i, l := range result {
			got[i] = l.GetSourceName()
		}

		// Then the named loader is forced last regardless of alphabetical order
		want := []string{"alpha", "zeta", "overlay"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("Expected %v, got %v", want, got)
		}
	})

	t.Run("CycleFallsBackToStableOrderWithoutDroppingLoaders", func(t *testing.T) {
		t.Parallel()

		// Given a dependency cycle a->b->a
		a := newLoader("a", "b")
		b := newLoader("b", "a")

		// When ordering
		got := order([]BlueprintLoader{b, a})

		// Then no loader is dropped and the fallback order is stable
		want := []string{"a", "b"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("Expected %v (no loaders dropped), got %v", want, got)
		}
	})

	t.Run("IgnoresEdgesToUnknownSources", func(t *testing.T) {
		t.Parallel()

		// Given a source that lists a dependency not present among the loaders
		got := order([]BlueprintLoader{newLoader("only", "missing")})

		// Then the unknown edge is ignored and the loader still appears
		if strings.Join(got, ",") != "only" {
			t.Errorf("Expected [only], got %v", got)
		}
	})
}

func TestCompositionOrder(t *testing.T) {
	t.Parallel()

	newLoader := func(name string, deps ...string) BlueprintLoader {
		sources := make([]blueprintv1alpha1.Source, 0, len(deps))
		for _, d := range deps {
			sources = append(sources, blueprintv1alpha1.Source{Name: d})
		}
		return &mockLoaderImpl{
			getSourceNameFunc: func() string { return name },
			getBlueprintFunc: func() *blueprintv1alpha1.Blueprint {
				return &blueprintv1alpha1.Blueprint{Sources: sources}
			},
		}
	}
	names := func(loaders []BlueprintLoader) string {
		out := make([]string, len(loaders))
		for i, l := range loaders {
			out[i] = l.GetSourceName()
		}
		return strings.Join(out, ",")
	}

	t.Run("SourceMergesAfterItsDependencyWithoutUserBlueprint", func(t *testing.T) {
		t.Parallel()

		// Given a template that lists core and no user blueprint, in every input order
		core := newLoader("core")
		template := newLoader("template", "core")
		h := &BaseBlueprintHandler{}

		for _, in := range [][]BlueprintLoader{{core, template}, {template, core}} {
			// When computing the composition order
			got, _ := h.compositionOrder(in)

			// Then core precedes the template
			if names(got) != "core,template" {
				t.Errorf("Expected core,template, got %s", names(got))
			}
		}
	})

	t.Run("InitializersFirstAndUserBlueprintLast", func(t *testing.T) {
		t.Parallel()

		// Given an initializer, a source, and a user blueprint
		init := newLoader("init")
		core := newLoader("core")
		user := newLoader("user", "core")
		h := &BaseBlueprintHandler{initLoaderNames: []string{"init"}, userBlueprintLoader: user}

		// When computing the composition order
		got, initNames := h.compositionOrder([]BlueprintLoader{core, init})

		// Then the order is init, core, user
		if names(got) != "init,core,user" {
			t.Errorf("Expected init,core,user, got %s", names(got))
		}
		if len(initNames) != 1 || initNames[0] != "init" {
			t.Errorf("Expected [init], got %v", initNames)
		}
	})
}

func TestPinnedSourceURL(t *testing.T) {
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	setup := func(t *testing.T, pin bool) (*BaseBlueprintHandler, *int) {
		t.Helper()
		mocks := setupHandlerMocks(t)
		resolves := 0
		mocks.ArtifactBuilder.ParseOCIRefFunc = (&artifact.ArtifactBuilder{}).ParseOCIRef
		mocks.ArtifactBuilder.ResolveDigestFunc = func(ociRef string) (string, error) {
			resolves++
			return digest, nil
		}
		handler := NewBlueprintHandler(mocks.Runtime, mocks.ArtifactBuilder)
		handler.sourcePins = make(map[string]sourcePin)
		handler.SetPinSourceDigests(pin)
		return handler, &resolves
	}

	t.Run("TagResolvesToDigestURL", func(t *testing.T) {
		// Given a source that uses a tag
		handler, resolves := setup(t, true)
		src := blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core:latest"}

		// When the handler picks the URL to load
		got, err := handler.pinnedSourceURL(src)

		// Then the loader reads the digest, and the pin records the declared URL
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if want := "oci://ghcr.io/windsorcli/core@" + digest; got != want {
			t.Errorf("Expected %q, got %q", want, got)
		}
		if *resolves != 1 {
			t.Errorf("Expected one resolve, got %d", *resolves)
		}
		if pin := handler.sourcePins["core"]; pin.url != src.Url || pin.digest != digest {
			t.Errorf("Unexpected pin %+v", pin)
		}
	})

	t.Run("TagWithCacheStillResolves", func(t *testing.T) {
		// Given a cache directory for the tag that holds an old artifact
		handler, resolves := setup(t, true)
		cached := 0
		handler.artifactBuilder.(*artifact.MockArtifact).GetCacheDirFunc = func(registry, repository, tag string) (string, error) {
			cached++
			return t.TempDir(), nil
		}

		// When the handler picks the URL to load
		got, err := handler.pinnedSourceURL(blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v1.2.3"})

		// Then it resolves the tag and does not read the tag cache
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !strings.HasSuffix(got, "@"+digest) {
			t.Errorf("Expected a digest URL, got %q", got)
		}
		if *resolves != 1 || cached != 0 {
			t.Errorf("Expected one resolve and no cache read, got %d and %d", *resolves, cached)
		}
	})

	t.Run("BareDigestIsAHold", func(t *testing.T) {
		// Given a source pinned to a bare digest
		handler, resolves := setup(t, true)
		src := blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core@sha256:aaaa"}

		// When the handler picks the URL to load
		got, err := handler.pinnedSourceURL(src)

		// Then it loads the URL as declared and makes no lookup
		if err != nil || got != src.Url {
			t.Fatalf("Expected %q, got %q (%v)", src.Url, got, err)
		}
		if *resolves != 0 || len(handler.sourcePins) != 0 {
			t.Errorf("Expected no resolve and no pin")
		}
	})

	t.Run("SemverRefAndPinOffLoadAsDeclared", func(t *testing.T) {
		// Given a source with ref.semver, and a handler with pinning off
		handler, resolves := setup(t, true)
		semver := blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v1", Ref: blueprintv1alpha1.Reference{SemVer: "~1"}}
		off, offResolves := setup(t, false)
		tagged := blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v1"}

		// When the handlers pick the URL to load
		gotSemver, err1 := handler.pinnedSourceURL(semver)
		gotOff, err2 := off.pinnedSourceURL(tagged)

		// Then both load as declared without a lookup
		if err1 != nil || err2 != nil || gotSemver != semver.Url || gotOff != tagged.Url {
			t.Errorf("Unexpected result %q %q %v %v", gotSemver, gotOff, err1, err2)
		}
		if *resolves != 0 || *offResolves != 0 {
			t.Errorf("Expected no resolve")
		}
	})

	t.Run("RefTagLoadsAsDeclared", func(t *testing.T) {
		// Given a source whose ref.tag differs from the tag in its URL
		handler, resolves := setup(t, true)
		src := blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core:latest", Ref: blueprintv1alpha1.Reference{Tag: "v1"}}

		// When the handler picks the URL to load
		got, err := handler.pinnedSourceURL(src)

		// Then it loads as declared, since the digest would belong to the wrong tag
		if err != nil || got != src.Url || *resolves != 0 {
			t.Errorf("Unexpected result %q %v, resolves %d", got, err, *resolves)
		}
	})

	t.Run("UnresolvableTagNamesTheSource", func(t *testing.T) {
		// Given a registry that cannot resolve the tag
		handler, _ := setup(t, true)
		handler.artifactBuilder.(*artifact.MockArtifact).ResolveDigestFunc = func(string) (string, error) {
			return "", errors.New("manifest unknown")
		}
		pulled := false
		handler.artifactBuilder.(*artifact.MockArtifact).PullFunc = func([]string) (map[string]string, error) {
			pulled = true
			return nil, nil
		}

		// When the handler picks the URL to load
		_, err := handler.pinnedSourceURL(blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core:latest"})

		// Then it fails with the source name, and it pulls nothing
		if err == nil || !strings.Contains(err.Error(), "'core'") {
			t.Fatalf("Expected an error that names core, got %v", err)
		}
		if pulled {
			t.Error("Expected no pull")
		}
	})
}

func TestApplySourcePins(t *testing.T) {
	t.Run("RestoresTagURLAndSetsDigest", func(t *testing.T) {
		// Given a composed source that carries the digest URL, and a pin for it
		mocks := setupHandlerMocks(t)
		handler := NewBlueprintHandler(mocks.Runtime, mocks.ArtifactBuilder)
		handler.sourcePins = map[string]sourcePin{"core": {url: "oci://ghcr.io/windsorcli/core:latest", digest: "sha256:abc"}}
		handler.composedBlueprint = &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{
			{Name: "core", Url: "oci://ghcr.io/windsorcli/core@sha256:abc"},
			{Name: "held", Url: "oci://ghcr.io/windsorcli/held@sha256:def"},
		}}

		// When the handler applies the pins
		handler.applySourcePins()

		// Then the pinned source keeps its tag and has the digest, and the held source is unchanged
		got := handler.composedBlueprint.Sources
		if got[0].Url != "oci://ghcr.io/windsorcli/core:latest" || got[0].Digest != "sha256:abc" {
			t.Errorf("Unexpected pinned source %+v", got[0])
		}
		if got[1].Url != "oci://ghcr.io/windsorcli/held@sha256:def" || got[1].Digest != "" {
			t.Errorf("Unexpected held source %+v", got[1])
		}
	})
}

func TestLoadSources_PinFailure(t *testing.T) {
	t.Run("FailsWithTheSourceNameWhenTheTagDoesNotResolve", func(t *testing.T) {
		// Given a user blueprint that lists an OCI source, and a registry that cannot resolve its tag
		mocks := setupHandlerMocks(t)
		mocks.ArtifactBuilder.ParseOCIRefFunc = (&artifact.ArtifactBuilder{}).ParseOCIRef
		mocks.ArtifactBuilder.ResolveDigestFunc = func(string) (string, error) { return "", errors.New("unreachable") }
		pulled := false
		mocks.ArtifactBuilder.PullFunc = func([]string) (map[string]string, error) {
			pulled = true
			return map[string]string{}, nil
		}
		handler := NewBlueprintHandler(mocks.Runtime, mocks.ArtifactBuilder)
		handler.sourcePins = make(map[string]sourcePin)
		handler.SetPinSourceDigests(true)
		handler.userBlueprintLoader = &mockLoaderImpl{getBlueprintFunc: func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{{Name: "core", Url: "oci://ghcr.io/windsorcli/core:latest"}}}
		}}

		// When the handler loads the sources
		err := handler.loadSources()

		// Then the error names the source, and no pull falls back to the cache
		if err == nil || !strings.Contains(err.Error(), "'core'") {
			t.Fatalf("Expected an error that names core, got %v", err)
		}
		if pulled {
			t.Error("Expected no pull")
		}
	})
}

func TestPinnedSourceURL_DigestLookup(t *testing.T) {
	const clusterDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const tagDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	src := blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v0.5.0"}
	setup := func(t *testing.T, lookup func(string, string) (string, error)) (*BaseBlueprintHandler, *int) {
		t.Helper()
		mocks := setupHandlerMocks(t)
		resolves := 0
		mocks.ArtifactBuilder.ParseOCIRefFunc = (&artifact.ArtifactBuilder{}).ParseOCIRef
		mocks.ArtifactBuilder.ResolveDigestFunc = func(string) (string, error) {
			resolves++
			return tagDigest, nil
		}
		handler := NewBlueprintHandler(mocks.Runtime, mocks.ArtifactBuilder)
		handler.sourcePins = make(map[string]sourcePin)
		handler.SetPinSourceDigests(true)
		handler.SetSourceDigestLookup(lookup)
		return handler, &resolves
	}

	t.Run("UsesTheDigestOfTheClusterAndResolvesNoTag", func(t *testing.T) {
		// Given a cluster that runs a digest for the source
		handler, resolves := setup(t, func(name, repository string) (string, error) {
			if name != "core" || repository != "oci://ghcr.io/windsorcli/core" {
				t.Errorf("Unexpected lookup %q %q", name, repository)
			}
			return clusterDigest, nil
		})

		// When the handler picks the URL to load
		got, err := handler.pinnedSourceURL(src)

		// Then it loads that digest, resolves no tag, and records the pin
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if want := "oci://ghcr.io/windsorcli/core@" + clusterDigest; got != want {
			t.Errorf("Expected %q, got %q", want, got)
		}
		if *resolves != 0 {
			t.Errorf("Expected no tag resolve, got %d", *resolves)
		}
		if pin := handler.sourcePins["core"]; pin.url != src.Url || pin.digest != clusterDigest {
			t.Errorf("Unexpected pin %+v", pin)
		}
	})

	t.Run("ResolvesTheTagWhenTheClusterHasNoDigest", func(t *testing.T) {
		// Given a cluster that has no digest for the source
		handler, resolves := setup(t, func(name, repository string) (string, error) { return "", nil })

		// When the handler picks the URL to load
		got, err := handler.pinnedSourceURL(src)

		// Then it resolves the tag as a full apply does
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if want := "oci://ghcr.io/windsorcli/core@" + tagDigest; got != want {
			t.Errorf("Expected %q, got %q", want, got)
		}
		if *resolves != 1 {
			t.Errorf("Expected one resolve, got %d", *resolves)
		}
	})

	t.Run("StopsWhenTheLookupFails", func(t *testing.T) {
		// Given a lookup that cannot read the cluster
		handler, resolves := setup(t, func(name, repository string) (string, error) { return "", errors.New("cluster unreachable") })

		// When the handler picks the URL to load
		_, err := handler.pinnedSourceURL(src)

		// Then it returns an error that names the source and does not resolve the tag
		if err == nil || !strings.Contains(err.Error(), "'core'") {
			t.Fatalf("Expected an error that names core, got %v", err)
		}
		if *resolves != 0 {
			t.Errorf("Expected no tag resolve, got %d", *resolves)
		}
	})

	t.Run("StopsWhenNoDigestAndTheTagDoesNotResolve", func(t *testing.T) {
		// Given a cluster without a digest and a registry that cannot resolve the tag
		handler, _ := setup(t, func(name, repository string) (string, error) { return "", nil })
		handler.artifactBuilder.(*artifact.MockArtifact).ResolveDigestFunc = func(string) (string, error) {
			return "", errors.New("unreachable")
		}

		// When the handler picks the URL to load
		_, err := handler.pinnedSourceURL(src)

		// Then it returns an error and does not fall back to the cache
		if err == nil || !strings.Contains(err.Error(), "'core'") {
			t.Fatalf("Expected an error that names core, got %v", err)
		}
	})

	t.Run("SkipsTheLookupForADigestURL", func(t *testing.T) {
		// Given a source that a bare digest holds
		called := false
		handler, _ := setup(t, func(name, repository string) (string, error) { called = true; return clusterDigest, nil })
		held := blueprintv1alpha1.Source{Name: "core", Url: "oci://ghcr.io/windsorcli/core@" + tagDigest}

		// When the handler picks the URL to load
		got, err := handler.pinnedSourceURL(held)

		// Then it loads the URL as declared and does not call the lookup
		if err != nil || got != held.Url {
			t.Fatalf("Expected %q, got %q (%v)", held.Url, got, err)
		}
		if called {
			t.Error("Expected no lookup")
		}
	})
}
