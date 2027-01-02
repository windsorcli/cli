package composer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/composer/terraform"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	terraformruntime "github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Setup
// =============================================================================

// ComposerTestMocks contains all the mock dependencies for testing the Composer
type ComposerTestMocks struct {
	ConfigHandler     config.ConfigHandler
	Shell             shell.Shell
	ArtifactBuilder   *artifact.MockArtifact
	BlueprintHandler  *blueprint.MockBlueprintHandler
	TerraformResolver *terraform.MockModuleResolver
	Runtime           *runtime.Runtime
}

// setupComposerMocks creates mock components for testing the Composer with optional overrides
func setupComposerMocks(t *testing.T, opts ...func(*ComposerTestMocks)) *ComposerTestMocks {
	t.Helper()

	// Create temporary directory for test
	tmpDir := t.TempDir()

	configHandler := config.NewMockConfigHandler()
	configHandler.GetConfigRootFunc = func() (string, error) {
		return tmpDir, nil
	}
	configHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return false
	}

	mockShell := shell.NewMockShell()
	mockShell.GetProjectRootFunc = func() (string, error) {
		return tmpDir, nil
	}

	// Create runtime
	rt := &runtime.Runtime{
		ContextName:   "test-context",
		ProjectRoot:   tmpDir,
		ConfigRoot:    filepath.Join(tmpDir, "contexts", "test-context"),
		TemplateRoot:  filepath.Join(tmpDir, "contexts", "_template"),
		ConfigHandler: configHandler,
		Shell:         mockShell,
		Evaluator:     evaluator.NewExpressionEvaluator(configHandler, tmpDir, filepath.Join(tmpDir, "contexts", "_template")),
	}

	// Create default mocks
	mocks := &ComposerTestMocks{
		ConfigHandler:     configHandler,
		Shell:             mockShell,
		ArtifactBuilder:   artifact.NewMockArtifact(),
		BlueprintHandler:  blueprint.NewMockBlueprintHandler(),
		TerraformResolver: terraform.NewMockModuleResolver(),
		Runtime:           rt,
	}

	// Apply any overrides
	for _, opt := range opts {
		opt(mocks)
	}

	return mocks
}

// createComposerWithMocks creates a Composer instance using the provided mocks
func createComposerWithMocks(mocks *ComposerTestMocks) *Composer {
	overrideComposer := &Composer{
		ArtifactBuilder:   mocks.ArtifactBuilder,
		BlueprintHandler:  mocks.BlueprintHandler,
		TerraformResolver: mocks.TerraformResolver,
	}
	return NewComposer(mocks.Runtime, overrideComposer)
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestComposer_NewComposer(t *testing.T) {
	t.Run("CreatesComposerWithDependencies", func(t *testing.T) {
		// Given mocks
		mocks := setupComposerMocks(t)

		// When creating a new composer
		composer := NewComposer(mocks.Runtime)

		// Then composer should be created
		if composer == nil {
			t.Fatal("Expected Composer to be created")
		}

		// And runtime dependencies should be set
		if composer.shell != mocks.Shell {
			t.Error("Expected shell to be set")
		}

		if composer.configHandler != mocks.ConfigHandler {
			t.Error("Expected config handler to be set")
		}

		// And all resource dependencies should be initialized
		if composer.ArtifactBuilder == nil {
			t.Error("Expected artifact builder to be initialized")
		}

		if composer.BlueprintHandler == nil {
			t.Error("Expected blueprint handler to be initialized")
		}

		if composer.TerraformResolver == nil {
			t.Error("Expected terraform resolver to be initialized")
		}
	})

	t.Run("UsesOverrideArtifactBuilder", func(t *testing.T) {
		// Given mocks with override artifact builder
		mocks := setupComposerMocks(t)
		customArtifactBuilder := artifact.NewMockArtifact()

		// When creating composer with override
		overrideComposer := &Composer{
			ArtifactBuilder: customArtifactBuilder,
		}
		composer := NewComposer(mocks.Runtime, overrideComposer)

		// Then composer should use the override
		if composer == nil {
			t.Fatal("Expected Composer to be created")
		}

		if composer.ArtifactBuilder != customArtifactBuilder {
			t.Error("Expected override artifact builder to be used")
		}

		// And other dependencies should still be initialized
		if composer.BlueprintHandler == nil {
			t.Error("Expected blueprint handler to be initialized")
		}

		if composer.TerraformResolver == nil {
			t.Error("Expected terraform resolver to be initialized")
		}
	})

	t.Run("UsesOverrideBlueprintHandler", func(t *testing.T) {
		// Given mocks with override blueprint handler
		mocks := setupComposerMocks(t)
		customBlueprintHandler := blueprint.NewMockBlueprintHandler()

		// When creating composer with override
		overrideComposer := &Composer{
			BlueprintHandler: customBlueprintHandler,
		}
		composer := NewComposer(mocks.Runtime, overrideComposer)

		// Then composer should use the override
		if composer == nil {
			t.Fatal("Expected Composer to be created")
		}

		if composer.BlueprintHandler != customBlueprintHandler {
			t.Error("Expected override blueprint handler to be used")
		}

		// And other dependencies should still be initialized
		if composer.ArtifactBuilder == nil {
			t.Error("Expected artifact builder to be initialized")
		}

		if composer.TerraformResolver == nil {
			t.Error("Expected terraform resolver to be initialized")
		}
	})

	t.Run("UsesOverrideTerraformResolver", func(t *testing.T) {
		// Given mocks with override terraform resolver
		mocks := setupComposerMocks(t)
		customTerraformResolver := terraform.NewMockModuleResolver()

		// When creating composer with override
		overrideComposer := &Composer{
			TerraformResolver: customTerraformResolver,
		}
		composer := NewComposer(mocks.Runtime, overrideComposer)

		// Then composer should use the override
		if composer == nil {
			t.Fatal("Expected Composer to be created")
		}

		if composer.TerraformResolver != customTerraformResolver {
			t.Error("Expected override terraform resolver to be used")
		}

		// And other dependencies should still be initialized
		if composer.ArtifactBuilder == nil {
			t.Error("Expected artifact builder to be initialized")
		}

		if composer.BlueprintHandler == nil {
			t.Error("Expected blueprint handler to be initialized")
		}
	})

	t.Run("UsesPartialOverrides", func(t *testing.T) {
		// Given mocks with partial overrides
		mocks := setupComposerMocks(t)
		customArtifactBuilder := artifact.NewMockArtifact()
		customTerraformResolver := terraform.NewMockModuleResolver()

		// When creating composer with partial overrides
		overrideComposer := &Composer{
			ArtifactBuilder:   customArtifactBuilder,
			TerraformResolver: customTerraformResolver,
		}
		composer := NewComposer(mocks.Runtime, overrideComposer)

		// Then composer should use overrides where provided
		if composer == nil {
			t.Fatal("Expected Composer to be created")
		}

		if composer.ArtifactBuilder != customArtifactBuilder {
			t.Error("Expected override artifact builder to be used")
		}

		if composer.TerraformResolver != customTerraformResolver {
			t.Error("Expected override terraform resolver to be used")
		}

		// And blueprint handler should be initialized (not overridden)
		if composer.BlueprintHandler == nil {
			t.Error("Expected blueprint handler to be initialized")
		}
	})

	t.Run("HandlesEmptyProjectRoot", func(t *testing.T) {
		// Given a runtime with empty ProjectRoot
		mocks := setupComposerMocks(t, func(m *ComposerTestMocks) {
			m.Runtime.ProjectRoot = ""
		})

		// When creating composer
		composer := NewComposer(mocks.Runtime)

		// Then composer should still be created (NewBlueprintHandler doesn't validate ProjectRoot)
		if composer == nil {
			t.Error("Expected Composer to be created even with empty ProjectRoot")
		}

		// And BlueprintHandler should be initialized
		if composer.BlueprintHandler == nil {
			t.Error("Expected BlueprintHandler to be initialized")
		}
	})

	t.Run("IgnoresNilOverride", func(t *testing.T) {
		// Given mocks
		mocks := setupComposerMocks(t)

		// When creating composer with nil override
		composer := NewComposer(mocks.Runtime, nil)

		// Then composer should be created with defaults
		if composer == nil {
			t.Fatal("Expected Composer to be created")
		}

		if composer.ArtifactBuilder == nil {
			t.Error("Expected artifact builder to be initialized")
		}

		if composer.BlueprintHandler == nil {
			t.Error("Expected blueprint handler to be initialized")
		}

		if composer.TerraformResolver == nil {
			t.Error("Expected terraform resolver to be initialized")
		}
	})
}

// =============================================================================
// Test Public Functions
// =============================================================================

func TestLoadBlueprintIfTerraformProject(t *testing.T) {
	t.Run("SkipsWhenTerraformDisabled", func(t *testing.T) {
		// Given terraform is disabled
		mocks := setupComposerMocks(t)
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return false
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		loadCalled := false
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			loadCalled = true
			return nil
		}

		// When LoadBlueprintIfTerraformProject is called
		overrideComposer := &Composer{BlueprintHandler: mocks.BlueprintHandler}
		err := LoadBlueprintIfTerraformProject(mocks.Runtime, true, overrideComposer)

		// Then no error is returned and LoadBlueprint is never called
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loadCalled {
			t.Error("Expected LoadBlueprint not to be called when terraform is disabled")
		}
	})

	t.Run("SkipsWhenNotInTerraformProject", func(t *testing.T) {
		// Given terraform is enabled but the project has no terraform components
		mocks := setupComposerMocks(t)
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return true
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		mocks.Runtime.TerraformProvider = &terraformruntime.MockTerraformProvider{
			IsInTerraformProjectFunc: func() bool { return false },
		}
		loadCalled := false
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			loadCalled = true
			return nil
		}

		// When LoadBlueprintIfTerraformProject is called
		overrideComposer := &Composer{BlueprintHandler: mocks.BlueprintHandler}
		err := LoadBlueprintIfTerraformProject(mocks.Runtime, true, overrideComposer)

		// Then no error is returned and LoadBlueprint is never called
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loadCalled {
			t.Error("Expected LoadBlueprint not to be called outside a terraform project")
		}
	})

	t.Run("LoadsAndSkipsValidationInATerraformProject", func(t *testing.T) {
		// Given terraform is enabled and the project has terraform components
		mocks := setupComposerMocks(t)
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return true
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		mocks.Runtime.TerraformProvider = &terraformruntime.MockTerraformProvider{
			IsInTerraformProjectFunc: func() bool { return true },
		}
		loadCalled := false
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			loadCalled = true
			return nil
		}
		allowUninitialized := false
		mocks.BlueprintHandler.SetAllowUninitializedFunc = func(allow bool) {
			allowUninitialized = allow
		}

		// When LoadBlueprintIfTerraformProject is called
		overrideComposer := &Composer{BlueprintHandler: mocks.BlueprintHandler}
		err := LoadBlueprintIfTerraformProject(mocks.Runtime, true, overrideComposer)

		// Then LoadBlueprint is called with validation skipped and an uninitialized context allowed
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !allowUninitialized {
			t.Error("Expected SetAllowUninitialized(true) to be called")
		}
		if !loadCalled {
			t.Error("Expected LoadBlueprint to be called inside a terraform project")
		}
		if !mocks.BlueprintHandler.SkipValidation() {
			t.Error("Expected SetSkipValidation(true) to be recorded")
		}
	})

	t.Run("ReturnsBlueprintLoadError", func(t *testing.T) {
		// Given LoadBlueprint fails
		mocks := setupComposerMocks(t)
		mockCH := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockCH.GetBoolFunc = func(key string, defaultValue ...bool) bool {
			if key == "terraform.enabled" {
				return true
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return false
		}
		mocks.Runtime.TerraformProvider = &terraformruntime.MockTerraformProvider{
			IsInTerraformProjectFunc: func() bool { return true },
		}
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return fmt.Errorf("blueprint parse failure")
		}

		// When LoadBlueprintIfTerraformProject is called
		overrideComposer := &Composer{BlueprintHandler: mocks.BlueprintHandler}
		err := LoadBlueprintIfTerraformProject(mocks.Runtime, true, overrideComposer)

		// Then the underlying error is returned
		if err == nil || !strings.Contains(err.Error(), "blueprint parse failure") {
			t.Errorf("Expected error to wrap the underlying failure, got %v", err)
		}
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestComposer_UseOriginalRegistries(t *testing.T) {
	setup := func(t *testing.T, values string, trusted bool) *Composer {
		t.Helper()
		mocks := setupComposerMocks(t)
		mocks.Shell.(*shell.MockShell).CheckTrustedDirectoryFunc = func() error {
			if trusted {
				return nil
			}
			return fmt.Errorf("not trusted")
		}
		if values != "" {
			if err := os.MkdirAll(mocks.Runtime.ConfigRoot, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(mocks.Runtime.ConfigRoot, "values.yaml"), []byte(values), 0644); err != nil {
				t.Fatal(err)
			}
		}
		return NewComposer(mocks.Runtime)
	}
	const mirror = "registries:\n  ghcr.io:\n    endpoint: mirror.example.com\n"

	for title, tc := range map[string]struct {
		values  string
		trusted bool
		want    []string
	}{
		"SaysNothingWithNoContext":            {trusted: true},
		"SaysNothingWithNoMirror":             {values: "registries:\n  ghcr.io: {}\n", trusted: true},
		"NamesTheOriginalRegistries":          {values: mirror, trusted: true, want: []string{originalRegistriesNotice}},
		"WarnsAboutAFileThatDoesNotParse":     {values: "registries: [", trusted: true, want: []string{"cannot read the registry settings"}},
		"AcceptsTheCAsOfATrustedDirectory":    {values: "pki:\n  trusted_cas: [ca]\n", trusted: true},
		"WarnsAboutCAsInAnUntrustedDirectory": {values: "pki:\n  trusted_cas: [ca]\n", want: []string{"pki.trusted_cas is not used"}},
	} {
		t.Run(title, func(t *testing.T) {
			// Given a composer for a context with the values
			composer := setup(t, tc.values, tc.trusted)

			// When it uses the original registries
			notices := composer.UseOriginalRegistries()

			// Then it returns the expected lines
			if len(notices) != len(tc.want) {
				t.Fatalf("expected %d lines, got %q", len(tc.want), notices)
			}
			for i, want := range tc.want {
				if !strings.Contains(notices[i], want) {
					t.Errorf("expected a line with %q, got %q", want, notices[i])
				}
			}
		})
	}

	t.Run("ReadsAReferenceFromItsOwnRegistry", func(t *testing.T) {
		// Given a composer for a context with a mirror of ghcr.io
		composer := setup(t, mirror, true)
		composer.UseOriginalRegistries()

		// When its registry client gets the reference to read
		ref, err := composer.builder.RegistryClient().ReadReference("ghcr.io/windsorcli/core:v0.1.0")

		// Then the reference is on ghcr.io
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if got := ref.Context().RegistryStr(); got != "ghcr.io" {
			t.Errorf("expected ghcr.io, got %s", got)
		}
	})
}

func TestComposer_SaveLayout(t *testing.T) {
	// startRegistry returns the host of a registry with the core:v1 blueprint, and its request count.
	startRegistry := func(t *testing.T, content string) (string, *atomic.Int32) {
		t.Helper()
		requests := &atomic.Int32{}
		backend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			backend.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		var layer bytes.Buffer
		gz := gzip.NewWriter(&layer)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{Name: "metadata.yaml", Mode: 0644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(tw.Close(), gz.Close()); err != nil {
			t.Fatal(err)
		}
		img, err := mutate.AppendLayers(empty.Image, static.NewLayer(layer.Bytes(), types.DockerLayer))
		if err != nil {
			t.Fatal(err)
		}
		host := strings.TrimPrefix(server.URL, "http://")
		ref, err := name.ParseReference(host + "/core:v1")
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(ref, img); err != nil {
			t.Fatal(err)
		}
		requests.Store(0)
		return host, requests
	}

	t.Run("SavesTheOriginalBlueprintWhenTheMirrorHasAnother", func(t *testing.T) {
		// Given a mirror with another blueprint under the same tag, which a connected composer puts in the cache
		original, _ := startRegistry(t, "name: original")
		mirror, mirrorRequests := startRegistry(t, "name: mirror")
		endpoint := "http://" + mirror
		mocks := setupComposerMocks(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetHeaderFunc = func() *cliconfig.Context {
			return &cliconfig.Context{Registries: map[string]cliconfig.Registry{original: {Endpoint: &endpoint}}}
		}
		url := "oci://" + original + "/core:v1"
		if _, err := NewComposer(mocks.Runtime).ArtifactBuilder.Pull([]string{url}); err != nil {
			t.Fatal(err)
		}
		if mirrorRequests.Swap(0) == 0 {
			t.Fatal("expected the connected composer to read from the mirror")
		}

		// When a composer that uses the original registries lists the artifacts and saves the layout
		composer := NewComposer(mocks.Runtime)
		composer.UseOriginalRegistries()
		if _, err := composer.ArtifactBuilder.Pull([]string{url}); err != nil {
			t.Fatal(err)
		}
		result, err := inventory.NewLister(mocks.Runtime, composer.ArtifactBuilder).List(
			&blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{{Name: "core", Url: url}}}, inventory.Options{})
		if err != nil {
			t.Fatal(err)
		}
		var archive bytes.Buffer
		gz := gzip.NewWriter(&archive)
		tw := tar.NewWriter(gz)
		chart := "name: app\nversion: 1.0.0\n"
		if err := tw.WriteHeader(&tar.Header{Name: "app/Chart.yaml", Mode: 0644, Size: int64(len(chart))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(chart)); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(tw.Close(), gz.Close()); err != nil {
			t.Fatal(err)
		}
		chartImage, err := mutate.AppendLayers(empty.Image,
			static.NewLayer(archive.Bytes(), types.MediaType("application/vnd.cncf.helm.chart.content.v1.tar+gzip")))
		if err != nil {
			t.Fatal(err)
		}
		chartRef, err := name.ParseReference(original + "/charts/app:1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(chartRef, chartImage); err != nil {
			t.Fatal(err)
		}
		result.Inventory.Artifacts = append(result.Inventory.Artifacts, inventory.Entry{
			Kind: inventory.KindChart, Transport: inventory.TransportOCI,
			Reference: original + "/charts/app", Name: "app", Version: "1.0.0",
		})
		directory := filepath.Join(t.TempDir(), "oci")
		artifacts, err := composer.SaveLayout(context.Background(), result, directory, "amd64")

		// Then the layout has the original blueprint and the chart, and the mirror gets no request
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		ref, err := name.ParseReference(original + "/core:v1")
		if err != nil {
			t.Fatal(err)
		}
		want, err := remote.Head(ref)
		if err != nil {
			t.Fatal(err)
		}
		if len(artifacts) != 2 || artifacts[0].Digest != want.Digest.String() || artifacts[1].Chart != "app:1.0.0" {
			t.Errorf("expected the blueprint %s and the chart, got %+v", want.Digest, artifacts)
		}
		if _, err := os.Stat(filepath.Join(directory, "blobs", "sha256", want.Digest.Hex)); err != nil {
			t.Errorf("expected the blueprint in the layout, got %v", err)
		}
		if n := mirrorRequests.Load(); n != 0 {
			t.Errorf("expected no request to the mirror, got %d", n)
		}
	})

	t.Run("FailsWhenAProjectFileNamesABlueprintWhoseDigestChanges", func(t *testing.T) {
		// Given an index, and a blueprint that names it by digest
		image, err := random.Image(16, 1)
		if err != nil {
			t.Fatal(err)
		}
		index := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{
			Add: image, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
		})
		digest, err := index.Digest()
		if err != nil {
			t.Fatal(err)
		}
		host, _ := startRegistry(t, "image: app@"+digest.String())
		app, err := name.ParseReference(host + "/app:v1")
		if err != nil {
			t.Fatal(err)
		}
		core, err := name.ParseReference(host + "/core:v1")
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.WriteIndex(app, index); err != nil {
			t.Fatal(err)
		}
		blueprint, err := remote.Head(core)
		if err != nil {
			t.Fatal(err)
		}
		entry := inventory.Entry{Kind: inventory.KindBlueprint, Reference: host + "/core", Digest: blueprint.Digest.String()}
		result := &inventory.Result{
			Inventory: inventory.Inventory{Artifacts: []inventory.Entry{
				{Kind: inventory.KindImage, Reference: host + "/app", Version: "v1", Digest: digest.String()},
			}},
			Tree: inventory.SourceTree{Sources: []inventory.SourceTree{{Name: "core", Entry: entry}}},
		}

		for _, file := range []string{
			"contexts/test-context/app/file.yaml", "contexts/_template/app/file.yaml",
			"kustomize/app/file.yaml", "terraform/app/file.yaml", "windsor.yaml",
		} {
			// And a file of the project that names the blueprint by digest
			mocks := setupComposerMocks(t)
			mocks.Runtime.ConfigRoot = filepath.Join(mocks.Runtime.ProjectRoot, "contexts", "test-context")
			mocks.Runtime.TemplateRoot = filepath.Join(mocks.Runtime.ProjectRoot, "contexts", "_template")
			path := filepath.Join(mocks.Runtime.ProjectRoot, filepath.FromSlash(file))
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("url: oci://core@"+entry.Digest), 0644); err != nil {
				t.Fatal(err)
			}
			composer := NewComposer(mocks.Runtime)
			composer.UseOriginalRegistries()

			// When the layout is saved
			_, err := composer.SaveLayout(context.Background(), result, filepath.Join(t.TempDir(), "oci"), "amd64")

			// Then the build stops
			if err == nil || !strings.Contains(err.Error(), "by digest") {
				t.Errorf("expected an error for the file %s, got %v", file, err)
			}
		}
	})

	t.Run("FailsWhenTheComposerCanReadAMirror", func(t *testing.T) {
		// Given a composer that did not select the original registries
		composer := NewComposer(setupComposerMocks(t).Runtime)

		// When it saves a layout
		_, err := composer.SaveLayout(context.Background(), &inventory.Result{}, t.TempDir(), "amd64")

		// Then it returns an error
		if err == nil || !strings.Contains(err.Error(), "original registries") {
			t.Errorf("expected an error about the original registries, got %v", err)
		}
	})
}

func TestComposer_ChooseArchitecture(t *testing.T) {
	t.Run("ReadsThePlatformAndTheValuesOfTheContext", func(t *testing.T) {
		// Given a metal context with a board
		mocks := setupComposerMocks(t)
		handler := mocks.ConfigHandler.(*config.MockConfigHandler)
		handler.GetStringFunc = func(key string, _ ...string) string {
			return map[string]string{"platform": "metal"}[key]
		}
		handler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"cluster": map[string]any{"controlplanes": map[string]any{"board": "rpi_5"}}}, nil
		}

		// When the CPU type is chosen
		choice, err := NewComposer(mocks.Runtime).ChooseArchitecture("")

		// Then it is the CPU type of the board
		if err != nil || choice.Architecture != "arm64" {
			t.Errorf("expected arm64, got %+v, %v", choice, err)
		}
	})

	t.Run("FailsWhenTheValuesCannotBeRead", func(t *testing.T) {
		// Given a context with values that cannot be read
		mocks := setupComposerMocks(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return nil, errors.New("the file is not valid")
		}

		// When the CPU type is chosen
		_, err := NewComposer(mocks.Runtime).ChooseArchitecture("")

		// Then the error stays
		if err == nil || !strings.Contains(err.Error(), "the file is not valid") {
			t.Errorf("expected the error of the values, got %v", err)
		}
	})
}

func TestComposer_BundleAirGap(t *testing.T) {
	t.Run("FailsWhenTheComposerCanReadAMirror", func(t *testing.T) {
		// Given a composer that did not select the original registries
		directory := filepath.Join(t.TempDir(), "prod")
		composer := NewComposer(setupComposerMocks(t).Runtime)

		// When it writes a bundle
		_, err := composer.BundleAirGap(
			context.Background(), &inventory.Result{}, directory, airgap.Choice{Architecture: "amd64"})

		// Then it returns an error and leaves no directory
		if err == nil || !strings.Contains(err.Error(), "original registries") {
			t.Errorf("expected an error about the original registries, got %v", err)
		}
		if _, err := os.Stat(directory); !os.IsNotExist(err) {
			t.Errorf("expected no directory, got %v", err)
		}
	})
}

func TestComposer_Bundle(t *testing.T) {
	t.Run("SuccessWithExplicitPath", func(t *testing.T) {
		// Given mocks with artifact builder
		mocks := setupComposerMocks(t)
		expectedPath := "/tmp/bundle.tar.gz"
		mocks.ArtifactBuilder.WriteFunc = func(outputPath string, tag string) (string, error) {
			return expectedPath, nil
		}
		composer := createComposerWithMocks(mocks)

		// When bundling with explicit path
		result, err := composer.Bundle("/tmp/bundle.tar.gz", "v1.0.0")

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And result should match expected path
		if result != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, result)
		}
	})

	t.Run("SuccessWithTag", func(t *testing.T) {
		// Given mocks with artifact builder
		mocks := setupComposerMocks(t)
		expectedPath := "/tmp/bundle-v1.0.0.tar.gz"
		mocks.ArtifactBuilder.WriteFunc = func(outputPath string, tag string) (string, error) {
			if tag != "v1.0.0" {
				t.Errorf("Expected tag v1.0.0, got %s", tag)
			}
			return expectedPath, nil
		}
		composer := createComposerWithMocks(mocks)

		// When bundling with tag
		result, err := composer.Bundle("/tmp/bundle.tar.gz", "v1.0.0")

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And result should match expected path
		if result != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, result)
		}
	})

	t.Run("SuccessWithRelativePath", func(t *testing.T) {
		// Given mocks with artifact builder
		mocks := setupComposerMocks(t)
		expectedPath := "bundle.tar.gz"
		mocks.ArtifactBuilder.WriteFunc = func(outputPath string, tag string) (string, error) {
			return expectedPath, nil
		}
		composer := createComposerWithMocks(mocks)

		// When bundling with relative path
		result, err := composer.Bundle("bundle.tar.gz", "")

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And result should match expected path
		if result != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, result)
		}
	})

	t.Run("ErrorFromArtifactBuilderWrite", func(t *testing.T) {
		// Given mocks with artifact builder that returns error
		mocks := setupComposerMocks(t)
		expectedError := "write failed"
		mocks.ArtifactBuilder.WriteFunc = func(outputPath string, tag string) (string, error) {
			return "", fmt.Errorf("%s", expectedError)
		}
		composer := createComposerWithMocks(mocks)

		// When bundling
		result, err := composer.Bundle("/tmp/bundle.tar.gz", "")

		// Then error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), expectedError) {
			t.Errorf("Expected error to contain %q, got: %v", expectedError, err)
		}

		// And result should be empty
		if result != "" {
			t.Errorf("Expected empty result on error, got: %s", result)
		}
	})
}

func TestComposer_Push(t *testing.T) {
	t.Run("SuccessWithFullURL", func(t *testing.T) {
		// Given mocks with artifact builder
		mocks := setupComposerMocks(t)
		registryBase := "ghcr.io"
		repoName := "test/repo"
		tag := "latest"
		mocks.ArtifactBuilder.BundleFunc = func() error {
			return nil
		}
		mocks.ArtifactBuilder.PushFunc = func(base string, repo string, tagValue string) error {
			if base != registryBase {
				t.Errorf("Expected registry base %s, got %s", registryBase, base)
			}
			if repo != repoName {
				t.Errorf("Expected repo name %s, got %s", repoName, repo)
			}
			if tagValue != tag {
				t.Errorf("Expected tag %s, got %s", tag, tagValue)
			}
			return nil
		}
		composer := createComposerWithMocks(mocks)

		// When pushing with full URL
		result, err := composer.Push("ghcr.io/test/repo:latest")

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And result should be correct URL
		expectedURL := "ghcr.io/test/repo:latest"
		if result != expectedURL {
			t.Errorf("Expected URL %s, got %s", expectedURL, result)
		}
	})

	t.Run("SuccessWithOCIPrefix", func(t *testing.T) {
		// Given mocks with artifact builder
		mocks := setupComposerMocks(t)
		mocks.ArtifactBuilder.BundleFunc = func() error {
			return nil
		}
		mocks.ArtifactBuilder.PushFunc = func(base string, repo string, tag string) error {
			return nil
		}
		composer := createComposerWithMocks(mocks)

		// When pushing with OCI prefix
		result, err := composer.Push("oci://ghcr.io/test/repo:v1.0.0")

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And result should be correct URL (without oci:// prefix)
		expectedURL := "ghcr.io/test/repo:v1.0.0"
		if result != expectedURL {
			t.Errorf("Expected URL %s, got %s", expectedURL, result)
		}
	})

	t.Run("SuccessWithoutTag", func(t *testing.T) {
		// Given mocks with artifact builder
		mocks := setupComposerMocks(t)
		mocks.ArtifactBuilder.BundleFunc = func() error {
			return nil
		}
		mocks.ArtifactBuilder.PushFunc = func(base string, repo string, tag string) error {
			if tag != "" {
				t.Errorf("Expected empty tag, got %s", tag)
			}
			return nil
		}
		composer := createComposerWithMocks(mocks)

		// When pushing without tag
		result, err := composer.Push("ghcr.io/test/repo")

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And result should be URL without tag
		expectedURL := "ghcr.io/test/repo"
		if result != expectedURL {
			t.Errorf("Expected URL %s, got %s", expectedURL, result)
		}
	})

	t.Run("ErrorFromParseRegistryURL", func(t *testing.T) {
		// Given mocks
		mocks := setupComposerMocks(t)
		composer := createComposerWithMocks(mocks)

		// When pushing with invalid URL
		result, err := composer.Push("invalid-url")

		// Then error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), "failed to parse registry URL") {
			t.Errorf("Expected error about parsing registry URL, got: %v", err)
		}

		// And result should be empty
		if result != "" {
			t.Errorf("Expected empty result on error, got: %s", result)
		}
	})

	t.Run("ErrorFromBundle", func(t *testing.T) {
		// Given mocks with artifact builder that fails on bundle
		mocks := setupComposerMocks(t)
		expectedError := "bundle failed"
		mocks.ArtifactBuilder.BundleFunc = func() error {
			return fmt.Errorf("%s", expectedError)
		}
		composer := createComposerWithMocks(mocks)

		// When pushing
		result, err := composer.Push("ghcr.io/test/repo:latest")

		// Then error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), expectedError) {
			t.Errorf("Expected error to contain %q, got: %v", expectedError, err)
		}

		// And result should be empty
		if result != "" {
			t.Errorf("Expected empty result on error, got: %s", result)
		}
	})

	t.Run("ErrorFromPush", func(t *testing.T) {
		// Given mocks with artifact builder that fails on push
		mocks := setupComposerMocks(t)
		expectedError := "push failed"
		mocks.ArtifactBuilder.BundleFunc = func() error {
			return nil
		}
		mocks.ArtifactBuilder.PushFunc = func(base string, repo string, tag string) error {
			return fmt.Errorf("%s", expectedError)
		}
		composer := createComposerWithMocks(mocks)

		// When pushing
		result, err := composer.Push("ghcr.io/test/repo:latest")

		// Then error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), expectedError) {
			t.Errorf("Expected error to contain %q, got: %v", expectedError, err)
		}

		// And result should be empty
		if result != "" {
			t.Errorf("Expected empty result on error, got: %s", result)
		}
	})
}

func TestComposer_Generate(t *testing.T) {
	t.Run("SuccessFullFlow", func(t *testing.T) {
		// Given mocks with all handlers succeeding
		mocks := setupComposerMocks(t)
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			return nil
		}
		mocks.TerraformResolver.ProcessModulesFunc = func() error {
			return nil
		}
		composer := createComposerWithMocks(mocks)

		// When generating
		err := composer.Generate()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
	})

	t.Run("SuccessWithOverwriteTrue", func(t *testing.T) {
		// Given mocks with all handlers succeeding
		mocks := setupComposerMocks(t)
		overwriteCalled := false
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			if len(overwrite) > 0 && overwrite[0] {
				overwriteCalled = true
			}
			return nil
		}
		mocks.TerraformResolver.ProcessModulesFunc = func() error {
			return nil
		}
		composer := createComposerWithMocks(mocks)

		// When generating with overwrite true
		err := composer.Generate(true)

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And overwrite should be passed to Write
		if !overwriteCalled {
			t.Error("Expected overwrite to be passed to Write")
		}
	})

	t.Run("SuccessWithOverwriteFalse", func(t *testing.T) {
		// Given mocks with all handlers succeeding
		mocks := setupComposerMocks(t)
		overwriteValue := true
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			if len(overwrite) > 0 {
				overwriteValue = overwrite[0]
			}
			return nil
		}
		mocks.TerraformResolver.ProcessModulesFunc = func() error {
			return nil
		}
		composer := createComposerWithMocks(mocks)

		// When generating with overwrite false
		err := composer.Generate(false)

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And overwrite should be false
		if overwriteValue {
			t.Error("Expected overwrite to be false")
		}
	})

	t.Run("SuccessWithTerraformEnabled", func(t *testing.T) {
		// Given mocks with terraform enabled
		mocks := setupComposerMocks(t)
		if mockConfigHandler, ok := mocks.ConfigHandler.(*config.MockConfigHandler); ok {
			mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
				if key == "terraform.enabled" {
					return true
				}
				if len(defaultValue) > 0 {
					return defaultValue[0]
				}
				return false
			}
		}
		generateTfvarsCalled := false
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			return nil
		}
		mocks.TerraformResolver.ProcessModulesFunc = func() error {
			return nil
		}
		mocks.TerraformResolver.GenerateTfvarsFunc = func(overwrite bool) error {
			generateTfvarsCalled = true
			return nil
		}
		composer := createComposerWithMocks(mocks)

		// When generating
		err := composer.Generate()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And GenerateTfvars should be called
		if !generateTfvarsCalled {
			t.Error("Expected GenerateTfvars to be called when terraform is enabled")
		}
	})

	t.Run("SuccessWithTerraformDisabled", func(t *testing.T) {
		// Given mocks with terraform disabled
		mocks := setupComposerMocks(t)
		if mockConfigHandler, ok := mocks.ConfigHandler.(*config.MockConfigHandler); ok {
			mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
				if key == "terraform.enabled" {
					return false
				}
				if len(defaultValue) > 0 {
					return defaultValue[0]
				}
				return false
			}
		}
		generateTfvarsCalled := false
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			return nil
		}
		mocks.TerraformResolver.ProcessModulesFunc = func() error {
			return nil
		}
		mocks.TerraformResolver.GenerateTfvarsFunc = func(overwrite bool) error {
			generateTfvarsCalled = true
			return nil
		}
		composer := createComposerWithMocks(mocks)

		// When generating
		err := composer.Generate()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And GenerateTfvars should not be called
		if generateTfvarsCalled {
			t.Error("Expected GenerateTfvars not to be called when terraform is disabled")
		}
	})

	t.Run("ErrorFromWrite", func(t *testing.T) {
		// Given mocks with Write failing
		mocks := setupComposerMocks(t)
		expectedError := "write failed"
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			return fmt.Errorf("%s", expectedError)
		}
		composer := createComposerWithMocks(mocks)

		// When generating
		err := composer.Generate()

		// Then error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), expectedError) {
			t.Errorf("Expected error to contain %q, got: %v", expectedError, err)
		}
	})

	t.Run("ErrorFromProcessModules", func(t *testing.T) {
		// Given mocks with ProcessModules failing
		mocks := setupComposerMocks(t)
		expectedError := "process modules failed"
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			return nil
		}
		mocks.TerraformResolver.ProcessModulesFunc = func() error {
			return fmt.Errorf("%s", expectedError)
		}
		composer := createComposerWithMocks(mocks)

		// When generating
		err := composer.Generate()

		// Then error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), expectedError) {
			t.Errorf("Expected error to contain %q, got: %v", expectedError, err)
		}
	})

	t.Run("ErrorFromWriteLocalGitignores", func(t *testing.T) {
		// Given mocks with writeLocalGitignores failing because ProjectRoot points
		// inside a regular file (MkdirAll of any child path returns ENOTDIR on all OSes)
		mocks := setupComposerMocks(t)
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			return nil
		}
		mocks.TerraformResolver.ProcessModulesFunc = func() error {
			return nil
		}
		blocker := filepath.Join(t.TempDir(), "blocker")
		if err := os.WriteFile(blocker, []byte{}, 0644); err != nil {
			t.Fatalf("Failed to create blocker file: %v", err)
		}
		mocks.Runtime.ProjectRoot = blocker
		composer := createComposerWithMocks(mocks)

		// When generating
		err := composer.Generate()

		// Then error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), "failed to write local gitignores") {
			t.Errorf("Expected error about writing local gitignores, got: %v", err)
		}
	})

	t.Run("ErrorFromGenerateTfvars", func(t *testing.T) {
		// Given mocks with GenerateTfvars failing
		mocks := setupComposerMocks(t)
		if mockConfigHandler, ok := mocks.ConfigHandler.(*config.MockConfigHandler); ok {
			mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
				if key == "terraform.enabled" {
					return true
				}
				if len(defaultValue) > 0 {
					return defaultValue[0]
				}
				return false
			}
		}
		expectedError := "generate tfvars failed"
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return nil
		}
		mocks.BlueprintHandler.WriteFunc = func(overwrite ...bool) error {
			return nil
		}
		mocks.TerraformResolver.ProcessModulesFunc = func() error {
			return nil
		}
		mocks.TerraformResolver.GenerateTfvarsFunc = func(overwrite bool) error {
			return fmt.Errorf("%s", expectedError)
		}
		composer := createComposerWithMocks(mocks)

		// When generating
		err := composer.Generate()

		// Then error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}

		if !strings.Contains(err.Error(), expectedError) {
			t.Errorf("Expected error to contain %q, got: %v", expectedError, err)
		}
	})
}

// =============================================================================
// Test Private Methods
// =============================================================================

func TestComposer_writeLocalGitignores(t *testing.T) {
	t.Run("WritesWindsorMarkerWhenMissing", func(t *testing.T) {
		// Given a composer with no pre-existing .windsor/.gitignore
		mocks := setupComposerMocks(t)
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And .windsor/.gitignore should exist with self-ignore content
		path := filepath.Join(mocks.Runtime.ProjectRoot, ".windsor", ".gitignore")
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Expected .windsor/.gitignore to be created, got error: %v", readErr)
		}
		if string(content) != "*\n" {
			t.Errorf("Expected self-ignore marker content, got: %q", string(content))
		}
	})

	t.Run("LeavesExistingWindsorGitignoreUntouched", func(t *testing.T) {
		// Given a composer with a pre-existing .windsor/.gitignore the user edited
		mocks := setupComposerMocks(t)
		windsorDir := filepath.Join(mocks.Runtime.ProjectRoot, ".windsor")
		if err := os.MkdirAll(windsorDir, 0750); err != nil {
			t.Fatalf("Failed to create .windsor: %v", err)
		}
		path := filepath.Join(windsorDir, ".gitignore")
		existing := "# user wrote this\n*.log\n"
		if err := os.WriteFile(path, []byte(existing), 0644); err != nil {
			t.Fatalf("Failed to seed .windsor/.gitignore: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And the user's file should be unchanged
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Failed to read .windsor/.gitignore: %v", readErr)
		}
		if string(content) != existing {
			t.Errorf("Expected user content preserved, got: %q", string(content))
		}
	})

	t.Run("SkipsVolumesWhenAbsent", func(t *testing.T) {
		// Given a composer with no .volumes/ directory
		mocks := setupComposerMocks(t)
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And .volumes/.gitignore should not be created
		path := filepath.Join(mocks.Runtime.ProjectRoot, ".volumes", ".gitignore")
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("Expected .volumes/.gitignore to not exist, got stat err: %v", err)
		}
	})

	t.Run("WritesVolumesMarkerWhenPresent", func(t *testing.T) {
		// Given a composer with .volumes/ pre-existing
		mocks := setupComposerMocks(t)
		volumesDir := filepath.Join(mocks.Runtime.ProjectRoot, ".volumes")
		if err := os.MkdirAll(volumesDir, 0750); err != nil {
			t.Fatalf("Failed to create .volumes: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And .volumes/.gitignore should exist with self-ignore content
		path := filepath.Join(volumesDir, ".gitignore")
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Expected .volumes/.gitignore to be created, got error: %v", readErr)
		}
		if string(content) != "*\n" {
			t.Errorf("Expected self-ignore marker content, got: %q", string(content))
		}
	})

	t.Run("WritesGitignoreOnlyIntoCurrentContext", func(t *testing.T) {
		// Given the current context, another context, a non-context folder, and a _template
		mocks := setupComposerMocks(t)
		root := mocks.Runtime.ProjectRoot
		for _, name := range []string{"test-context", "prod", "loft", "_template"} {
			if err := os.MkdirAll(filepath.Join(root, "contexts", name), 0750); err != nil {
				t.Fatalf("Failed to create context dir %s: %v", name, err)
			}
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And the current context should have a .gitignore with cred dirs
		expected := ".kube/\n.talos/\n.omni/\n.aws/\n.azure/\n.gcp/\n.vsphere/\n.env\n"
		content, readErr := os.ReadFile(filepath.Join(mocks.Runtime.ConfigRoot, ".gitignore"))
		if readErr != nil {
			t.Fatalf("Expected current context .gitignore, got error: %v", readErr)
		}
		if string(content) != expected {
			t.Errorf("Current context .gitignore content mismatch: got %q", string(content))
		}

		// And the other folders under contexts/ should have no .gitignore
		for _, name := range []string{"prod", "loft", "_template"} {
			path := filepath.Join(root, "contexts", name, ".gitignore")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("Expected contexts/%s/.gitignore to not exist, got stat err: %v", name, err)
			}
		}
	})

	t.Run("BackfillsMissingLineIntoExistingContextGitignore", func(t *testing.T) {
		// Given a context whose .gitignore predates the ".env" line addition
		mocks := setupComposerMocks(t)
		contextDir := mocks.Runtime.ConfigRoot
		if err := os.MkdirAll(contextDir, 0750); err != nil {
			t.Fatalf("Failed to create context dir: %v", err)
		}
		staleContent := ".kube/\n.talos/\n.omni/\n.aws/\n.azure/\n.gcp/\n.vsphere/\n"
		path := filepath.Join(contextDir, ".gitignore")
		if err := os.WriteFile(path, []byte(staleContent), 0644); err != nil {
			t.Fatalf("Failed to seed stale .gitignore: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And the missing lines should be appended
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Failed to read .gitignore: %v", readErr)
		}
		if string(content) != staleContent+".env\n" {
			t.Errorf("Expected missing lines to be backfilled, got: %q", string(content))
		}
	})

	t.Run("PreservesUserLinesWhenBackfillingContextGitignore", func(t *testing.T) {
		// Given a context .gitignore with a user-added line and no ".env" line
		mocks := setupComposerMocks(t)
		contextDir := mocks.Runtime.ConfigRoot
		if err := os.MkdirAll(contextDir, 0750); err != nil {
			t.Fatalf("Failed to create context dir: %v", err)
		}
		staleContent := ".kube/\n.talos/\n.omni/\n.aws/\n.azure/\n.gcp/\n.vsphere/\n*.bak\n"
		path := filepath.Join(contextDir, ".gitignore")
		if err := os.WriteFile(path, []byte(staleContent), 0644); err != nil {
			t.Fatalf("Failed to seed stale .gitignore: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		if err := composer.writeLocalGitignores(); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the user's line should be preserved and the missing lines appended
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Failed to read .gitignore: %v", readErr)
		}
		if string(content) != staleContent+".env\n" {
			t.Errorf("Expected user line preserved and missing lines appended, got: %q", string(content))
		}
	})

	t.Run("BackfillsMissingVsphereLineIntoExistingContextGitignore", func(t *testing.T) {
		// Given a context whose .gitignore predates the ".vsphere/" line addition
		mocks := setupComposerMocks(t)
		contextDir := mocks.Runtime.ConfigRoot
		if err := os.MkdirAll(contextDir, 0750); err != nil {
			t.Fatalf("Failed to create context dir: %v", err)
		}
		staleContent := ".kube/\n.talos/\n.omni/\n.aws/\n.azure/\n.gcp/\n.env\n"
		path := filepath.Join(contextDir, ".gitignore")
		if err := os.WriteFile(path, []byte(staleContent), 0644); err != nil {
			t.Fatalf("Failed to seed stale .gitignore: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		if err := composer.writeLocalGitignores(); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the missing ".vsphere/" line should be appended
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Failed to read .gitignore: %v", readErr)
		}
		if string(content) != staleContent+".vsphere/\n" {
			t.Errorf("Expected .vsphere/ to be backfilled, got: %q", string(content))
		}
	})

	t.Run("LeavesSecretsLinesInExistingContextGitignore", func(t *testing.T) {
		// Given a context .gitignore that an earlier version wrote with the secrets lines
		mocks := setupComposerMocks(t)
		contextDir := mocks.Runtime.ConfigRoot
		if err := os.MkdirAll(contextDir, 0750); err != nil {
			t.Fatalf("Failed to create context dir: %v", err)
		}
		oldContent := ".kube/\n.talos/\n.omni/\n.aws/\n.azure/\n.gcp/\n.vsphere/\n.env\nsecrets.yaml\nsecrets.yml\n"
		path := filepath.Join(contextDir, ".gitignore")
		if err := os.WriteFile(path, []byte(oldContent), 0644); err != nil {
			t.Fatalf("Failed to seed .gitignore: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		if err := composer.writeLocalGitignores(); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the file should be unchanged
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Failed to read .gitignore: %v", readErr)
		}
		if string(content) != oldContent {
			t.Errorf("Expected .gitignore unchanged, got: %q", string(content))
		}
	})

	t.Run("KeepsUserLinesWhenSecretsLinesArePresent", func(t *testing.T) {
		// Given a context .gitignore with the secrets lines, user lines, and a missing default line
		mocks := setupComposerMocks(t)
		contextDir := mocks.Runtime.ConfigRoot
		if err := os.MkdirAll(contextDir, 0750); err != nil {
			t.Fatalf("Failed to create context dir: %v", err)
		}
		oldContent := ".kube/\n*.bak\nsecrets.yaml\nsecrets.yml\nnotes/\n"
		path := filepath.Join(contextDir, ".gitignore")
		if err := os.WriteFile(path, []byte(oldContent), 0644); err != nil {
			t.Fatalf("Failed to seed .gitignore: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		if err := composer.writeLocalGitignores(); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then every existing line should stay and the missing default lines should be appended
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Failed to read .gitignore: %v", readErr)
		}
		expected := oldContent + ".talos/\n.omni/\n.aws/\n.azure/\n.gcp/\n.vsphere/\n.env\n"
		if string(content) != expected {
			t.Errorf("Expected user lines kept and defaults appended, got: %q", string(content))
		}
	})

	t.Run("DoesNotIgnoreSecretsFilesInNewContextGitignore", func(t *testing.T) {
		// Given a composer with a context directory and no .gitignore
		mocks := setupComposerMocks(t)
		if err := os.MkdirAll(mocks.Runtime.ConfigRoot, 0750); err != nil {
			t.Fatalf("Failed to create context dir: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		if err := composer.writeLocalGitignores(); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then no secrets file should appear in the .gitignore
		content, readErr := os.ReadFile(filepath.Join(mocks.Runtime.ConfigRoot, ".gitignore"))
		if readErr != nil {
			t.Fatalf("Failed to read .gitignore: %v", readErr)
		}
		if strings.Contains(string(content), "secrets") {
			t.Errorf("Expected no secrets entry, got: %q", string(content))
		}
	})

	t.Run("IsIdempotentWhenEnvLineAlreadyPresent", func(t *testing.T) {
		// Given a context .gitignore that already has every current line
		mocks := setupComposerMocks(t)
		contextDir := mocks.Runtime.ConfigRoot
		if err := os.MkdirAll(contextDir, 0750); err != nil {
			t.Fatalf("Failed to create context dir: %v", err)
		}
		path := filepath.Join(contextDir, ".gitignore")
		if err := os.WriteFile(path, []byte(contextIgnoreContent), 0644); err != nil {
			t.Fatalf("Failed to seed .gitignore: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		if err := composer.writeLocalGitignores(); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the file should be unchanged
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("Failed to read .gitignore: %v", readErr)
		}
		if string(content) != contextIgnoreContent {
			t.Errorf("Expected .gitignore unchanged, got: %q", string(content))
		}
	})

	t.Run("SkipsContextsWhenDirectoryAbsent", func(t *testing.T) {
		// Given a composer with no contexts/ directory
		mocks := setupComposerMocks(t)
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
	})

	t.Run("DoesNotTouchProjectRootGitignore", func(t *testing.T) {
		// Given a composer with a project-root .gitignore containing user content
		mocks := setupComposerMocks(t)
		rootGitignore := filepath.Join(mocks.Runtime.ProjectRoot, ".gitignore")
		userContent := "node_modules/\n*.log\n"
		if err := os.WriteFile(rootGitignore, []byte(userContent), 0644); err != nil {
			t.Fatalf("Failed to seed project root .gitignore: %v", err)
		}
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then no error should occur
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// And the project-root .gitignore should be byte-identical to what the user wrote
		content, readErr := os.ReadFile(rootGitignore)
		if readErr != nil {
			t.Fatalf("Failed to read project-root .gitignore: %v", readErr)
		}
		if string(content) != userContent {
			t.Errorf("Project-root .gitignore was modified; got: %q", string(content))
		}
	})

	t.Run("ErrorWhenWindsorParentUncreatable", func(t *testing.T) {
		// Given a composer whose ProjectRoot points inside a regular file, so
		// MkdirAll of any child path fails with ENOTDIR on every supported OS
		mocks := setupComposerMocks(t)
		blocker := filepath.Join(t.TempDir(), "blocker")
		if err := os.WriteFile(blocker, []byte{}, 0644); err != nil {
			t.Fatalf("Failed to create blocker file: %v", err)
		}
		mocks.Runtime.ProjectRoot = blocker
		composer := createComposerWithMocks(mocks)

		// When writing local gitignores
		err := composer.writeLocalGitignores()

		// Then an error should be returned
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "failed to ensure .windsor directory") {
			t.Errorf("Expected error about ensuring .windsor directory, got: %v", err)
		}
	})
}
