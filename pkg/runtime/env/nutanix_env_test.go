package env_test

import (
	"fmt"
	"strings"
	"testing"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/env"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Test Setup
// =============================================================================

// setupNutanixEnvMocks returns mocks whose config handler serves header as the context config.
func setupNutanixEnvMocks(t *testing.T, header *cliconfig.Context) *EnvTestMocks {
	t.Helper()
	mocks := setupEnvMocks(t)
	handler := config.NewMockConfigHandler()
	handler.GetHeaderFunc = func() *cliconfig.Context { return header }
	mocks.ConfigHandler = handler
	return mocks
}

// nutanixStr returns a pointer to s.
func nutanixStr(s string) *string { return &s }

// =============================================================================
// Test Public Methods
// =============================================================================

// TestNutanixEnv_GetEnvVars covers the NUTANIX_* vars and how the password is resolved.
func TestNutanixEnv_GetEnvVars(t *testing.T) {
	port := 9440
	insecure := true

	t.Run("ExportsAllSettings", func(t *testing.T) {
		// Given a full nutanix block with a password expression
		header := &cliconfig.Context{Nutanix: &cliconfig.Nutanix{
			Endpoint: nutanixStr("prism.example.com"),
			Port:     &port,
			Username: nutanixStr("admin"),
			Password: nutanixStr(`${secret("sops.nutanix_password")}`),
			Insecure: &insecure,
		}}
		mocks := setupNutanixEnvMocks(t, header)
		eval := &evaluator.MockExpressionEvaluator{EvaluateFunc: func(expr string, _ string, _ map[string]any, deferred bool) (any, error) {
			if expr != `${secret("sops.nutanix_password")}` || !deferred {
				t.Errorf("unexpected evaluate call: %q deferred=%v", expr, deferred)
			}
			return "s3cret", nil
		}}
		var registered []string
		mocks.Shell.RegisterSecretFunc = func(v string) { registered = append(registered, v) }
		printer := env.NewNutanixEnvPrinter(mocks.Shell, mocks.ConfigHandler, eval)

		// When the env vars are read
		vars, err := printer.GetEnvVars()

		// Then each setting maps to its NUTANIX_ variable and the password registers as a secret
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		want := map[string]string{
			"NUTANIX_ENDPOINT": "prism.example.com",
			"NUTANIX_PORT":     "9440",
			"NUTANIX_USERNAME": "admin",
			"NUTANIX_PASSWORD": "s3cret",
			"NUTANIX_INSECURE": "true",
		}
		if len(vars) != len(want) {
			t.Errorf("got %d vars, want %d: %v", len(vars), len(want), vars)
		}
		for k, v := range want {
			if vars[k] != v {
				t.Errorf("%s = %q, want %q", k, vars[k], v)
			}
		}
		if len(registered) != 1 || registered[0] != "s3cret" {
			t.Errorf("registered secrets = %v, want [s3cret]", registered)
		}
		managed := strings.Join(printer.GetManagedEnv(), ",")
		for k := range want {
			if !strings.Contains(managed, k) {
				t.Errorf("%s is not registered as managed", k)
			}
		}
	})

	t.Run("OmitsUnsetFields", func(t *testing.T) {
		// Given a nutanix block with only an endpoint
		header := &cliconfig.Context{Nutanix: &cliconfig.Nutanix{Endpoint: nutanixStr("prism.example.com")}}
		mocks := setupNutanixEnvMocks(t, header)
		printer := env.NewNutanixEnvPrinter(mocks.Shell, mocks.ConfigHandler, nil)

		// When the env vars are read
		vars, err := printer.GetEnvVars()

		// Then only NUTANIX_ENDPOINT is set
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(vars) != 1 || vars["NUTANIX_ENDPOINT"] != "prism.example.com" {
			t.Errorf("vars = %v, want only NUTANIX_ENDPOINT", vars)
		}
	})

	t.Run("ReturnsEmptyWithoutNutanixBlock", func(t *testing.T) {
		// Given a context with no nutanix block
		mocks := setupNutanixEnvMocks(t, &cliconfig.Context{})
		printer := env.NewNutanixEnvPrinter(mocks.Shell, mocks.ConfigHandler, nil)

		// When the env vars are read
		vars, err := printer.GetEnvVars()

		// Then no variable is set
		if err != nil || len(vars) != 0 {
			t.Errorf("got vars=%v err=%v, want none", vars, err)
		}
	})

	t.Run("RejectsLiteralPassword", func(t *testing.T) {
		// Given a literal password in the nutanix block
		header := &cliconfig.Context{Nutanix: &cliconfig.Nutanix{Password: nutanixStr("plain-text")}}
		mocks := setupNutanixEnvMocks(t, header)
		eval := &evaluator.MockExpressionEvaluator{EvaluateFunc: func(string, string, map[string]any, bool) (any, error) {
			t.Error("the evaluator must not run for a literal")
			return nil, nil
		}}
		printer := env.NewNutanixEnvPrinter(mocks.Shell, mocks.ConfigHandler, eval)

		// When the env vars are read
		_, err := printer.GetEnvVars()

		// Then the printer returns an error that names the field and omits the value
		if err == nil || !strings.Contains(err.Error(), "nutanix.password") {
			t.Fatalf("expected an error naming nutanix.password, got %v", err)
		}
		if strings.Contains(err.Error(), "plain-text") {
			t.Errorf("error leaks the literal value: %v", err)
		}
	})

	t.Run("ReturnsErrorWhenEvaluationFails", func(t *testing.T) {
		// Given a password expression that fails to resolve
		header := &cliconfig.Context{Nutanix: &cliconfig.Nutanix{Password: nutanixStr(`${secret("sops.missing")}`)}}
		mocks := setupNutanixEnvMocks(t, header)
		eval := &evaluator.MockExpressionEvaluator{EvaluateFunc: func(string, string, map[string]any, bool) (any, error) {
			return nil, fmt.Errorf("no such key")
		}}
		printer := env.NewNutanixEnvPrinter(mocks.Shell, mocks.ConfigHandler, eval)

		// When the env vars are read
		_, err := printer.GetEnvVars()

		// Then the printer wraps the failure
		if err == nil || !strings.Contains(err.Error(), "nutanix.password") {
			t.Fatalf("expected a wrapped error, got %v", err)
		}
	})

	t.Run("ReturnsErrorWithoutEvaluator", func(t *testing.T) {
		// Given a password expression and no evaluator
		header := &cliconfig.Context{Nutanix: &cliconfig.Nutanix{Password: nutanixStr(`${env("X")}`)}}
		mocks := setupNutanixEnvMocks(t, header)
		printer := env.NewNutanixEnvPrinter(mocks.Shell, mocks.ConfigHandler, nil)

		// When the env vars are read
		_, err := printer.GetEnvVars()

		// Then the printer returns an error
		if err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("EmptyEvaluationYieldsEmptyPassword", func(t *testing.T) {
		// Given an expression that evaluates to nil
		header := &cliconfig.Context{Nutanix: &cliconfig.Nutanix{Password: nutanixStr(`${env("UNSET")}`)}}
		mocks := setupNutanixEnvMocks(t, header)
		eval := &evaluator.MockExpressionEvaluator{}
		printer := env.NewNutanixEnvPrinter(mocks.Shell, mocks.ConfigHandler, eval)

		// When the env vars are read
		vars, err := printer.GetEnvVars()

		// Then NUTANIX_PASSWORD is empty
		if err != nil || vars["NUTANIX_PASSWORD"] != "" {
			t.Errorf("got vars=%v err=%v", vars, err)
		}
	})
}

// TestNewNutanixEnvPrinter_Panics covers the constructor's nil argument panics.
func TestNewNutanixEnvPrinter_Panics(t *testing.T) {
	mocks := setupNutanixEnvMocks(t, &cliconfig.Context{})
	t.Run("NilShell", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("expected panic")
			}
		}()
		env.NewNutanixEnvPrinter(nil, mocks.ConfigHandler, nil)
	})
	t.Run("NilConfigHandler", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("expected panic")
			}
		}()
		env.NewNutanixEnvPrinter(mocks.Shell, nil, nil)
	})
}
