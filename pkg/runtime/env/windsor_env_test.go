package env_test

import (
	"os"
	"testing"

	"github.com/windsorcli/cli/pkg/runtime/env"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Test Setup
// =============================================================================

// setupWindsorEnvMocks is setupEnvMocks plus an environment map, a fixed session token and a real
// LookupEnv. Passing a ConfigHandler in overrides skips the map.
func setupWindsorEnvMocks(t *testing.T, overrides ...*EnvTestMocks) *EnvTestMocks {
	t.Helper()
	mocks := setupEnvMocks(t, overrides...)

	// An injected ConfigHandler keeps whatever config the test gave it.
	if len(overrides) == 0 || overrides[0] == nil || overrides[0].ConfigHandler == nil {
		configStr := `
version: v1alpha1
contexts:
  mock-context:
    environment:
      TEST_VAR: test_value
      SECRET_VAR: "{{secret_name}}"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		mocks.ConfigHandler.SetContext("mock-context")
	}

	projectRoot, err := mocks.Shell.GetProjectRoot()
	if err != nil {
		t.Fatalf("Failed to get project root: %v", err)
	}

	mocks.Shims.LookupEnv = func(key string) (string, bool) {
		val, ok := os.LookupEnv(key)
		return val, ok
	}

	mocks.Shell.GetSessionTokenFunc = func() (string, error) {
		return "mock-token", nil
	}

	t.Cleanup(func() {
		os.Unsetenv("NO_CACHE")
		os.Unsetenv("WINDSOR_MANAGED_ENV")
		mocks.Shell.ResetSessionToken()
	})

	t.Setenv("WINDSOR_CONTEXT", "mock-context")
	t.Setenv("WINDSOR_PROJECT_ROOT", projectRoot)

	return mocks
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestWindsorEnv_PostEnvHook checks that the hook does nothing and returns no error.
func TestWindsorEnv_PostEnvHook(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		// Given a WindsorEnvPrinter
		mocks := setupWindsorEnvMocks(t)
		windsorEnvPrinter := env.NewWindsorEnvPrinter(mocks.Shell, mocks.ConfigHandler, nil, []env.EnvPrinter{})

		// When PostEnvHook is called
		err := windsorEnvPrinter.PostEnvHook()

		// Then no error should be returned
		if err != nil {
			t.Errorf("PostEnvHook() returned an error: %v", err)
		}
	})
}

// TestWindsorEnv_Initialize covers the constructor.
func TestWindsorEnv_Initialize(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		// Given a WindsorEnvPrinter
		mocks := setupWindsorEnvMocks(t)
		printer := env.NewWindsorEnvPrinter(mocks.Shell, mocks.ConfigHandler, nil, []env.EnvPrinter{})
		printer.SetShims(mocks.Shims)

		// Then printer should be created
		if printer == nil {
			t.Fatal("Expected printer to be created")
		}
	})

	t.Run("WithEvaluator", func(t *testing.T) {
		// Given a WindsorEnvPrinter with an evaluator
		mocks := setupWindsorEnvMocks(t)
		mockEval := evaluator.NewMockExpressionEvaluator()
		printer := env.NewWindsorEnvPrinter(mocks.Shell, mocks.ConfigHandler, mockEval, []env.EnvPrinter{})

		// Then printer should be created with evaluator
		if printer == nil {
			t.Fatal("Expected printer to be created")
		}
		if printer.Evaluator() == nil {
			t.Error("Expected evaluator to be set")
		}
	})
}
