// Tests for BaseVirt, and the setup the other internal tests build on.

package virt

import (
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/shirou/gopsutil/mem"
	sharedshims "github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

type VirtTestMocks struct {
	Runtime       *runtime.Runtime
	ConfigHandler config.ConfigHandler
	Shell         *shell.MockShell
	Shims         *Shims
}

// setupDefaultShims returns stub shims for an 8GB, 4 CPU x86_64 host whose file writes do nothing. A shared
// shim it doesn't set stays nil, so a call to it panics.
func setupDefaultShims() *Shims {
	shims := &Shims{}
	shims.Shims = sharedshims.Shims{
		Setenv: func(key, value string) error {
			return os.Setenv(key, value)
		},
		JsonUnmarshal: func(data []byte, v any) error {
			return json.Unmarshal(data, v)
		},
		Getenv: func(key string) string {
			return ""
		},
		UserHomeDir: func() (string, error) {
			return "/tmp", nil
		},
		MkdirAll: func(path string, perm os.FileMode) error {
			return nil
		},
		WriteFile: func(name string, data []byte, perm os.FileMode) error {
			return nil
		},
		Rename: func(oldpath, newpath string) error {
			return nil
		},
		Remove: func(name string) error {
			return nil
		},
		Stat: func(name string) (os.FileInfo, error) {
			return nil, nil
		},
		ReadFile: func(name string) ([]byte, error) {
			return nil, os.ErrNotExist
		},
		YamlMarshal: func(v any) ([]byte, error) {
			return yaml.Marshal(v)
		},
	}
	shims.GOARCH = func() string {
		return "x86_64"
	}
	shims.NumCPU = func() int {
		return 4
	}
	shims.VirtualMemory = func() (*mem.VirtualMemoryStat, error) {
		return &mem.VirtualMemoryStat{
			Total: 8 * 1024 * 1024 * 1024, // 8GB
		}, nil
	}
	shims.NewYAMLEncoder = func(w io.Writer, opts ...yaml.EncodeOption) YAMLEncoder {
		return &mockYAMLEncoder{
			encodeFunc: func(v any) error {
				return nil
			},
			closeFunc: func() error {
				return nil
			},
		}
	}

	return shims
}

// setupVirtMocks builds a runtime for "mock-context" with a real config handler and a mock shell. It changes
// directory and sets env vars, so don't use it in parallel tests. The returned Shims aren't wired to anything.
func setupVirtMocks(t *testing.T, opts ...func(*VirtTestMocks)) *VirtTestMocks {
	t.Helper()

	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get working directory: %v", err)
	}

	tmpDir := t.TempDir()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("Failed to change to temp directory: %v", err)
	}

	os.Setenv("WINDSOR_PROJECT_ROOT", tmpDir)

	mockShell := shell.NewMockShell()
	// Each call returns a new directory, not tmpDir.
	mockShell.GetProjectRootFunc = func() (string, error) {
		return t.TempDir(), nil
	}

	configHandler := config.NewConfigHandler(mockShell)

	rt := &runtime.Runtime{
		ProjectRoot:   tmpDir,
		ConfigRoot:    tmpDir,
		TemplateRoot:  tmpDir,
		ContextName:   "mock-context",
		ConfigHandler: configHandler,
		Shell:         mockShell,
	}
	configHandler.SetContext("mock-context")

	defaultConfigStr := `
contexts:
  mock-context:
    dns:
      domain: mock.domain.com
      enabled: true
    workstation:
      dns:
        address: 10.0.0.53
    network:
      cidr_block: 10.0.0.0/24
    docker:
      enabled: true
      compose_file: docker-compose.yml`

	if err := configHandler.LoadConfigString(defaultConfigStr); err != nil {
		t.Fatalf("Failed to load default config string: %v", err)
	}

	t.Cleanup(func() {
		os.Unsetenv("WINDSOR_PROJECT_ROOT")
		os.Unsetenv("COMPOSE_FILE")
		os.Unsetenv("WINDSOR_CONTEXT")
		if err := os.Chdir(origDir); err != nil {
			t.Logf("Warning: Failed to change back to original directory: %v", err)
		}
	})

	mocks := &VirtTestMocks{
		Runtime:       rt,
		ConfigHandler: configHandler,
		Shell:         mockShell,
		Shims:         setupDefaultShims(),
	}

	for _, opt := range opts {
		opt(mocks)
	}

	return mocks
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestVirt_Initialize checks that NewBaseVirt returns a value. All three cases run the same check, and none
// of them triggers a resolution error.
func TestVirt_Initialize(t *testing.T) {
	setup := func(t *testing.T) (*VirtTestMocks, *BaseVirt) {
		t.Helper()
		mocks := setupVirtMocks(t)
		virt := NewBaseVirt(mocks.Runtime)
		virt.shims = mocks.Shims
		return mocks, virt
	}

	t.Run("Success", func(t *testing.T) {
		// Given a Virt with a mock runtime
		_, virt := setup(t)

		// Then the service should be properly initialized
		if virt == nil {
			t.Fatal("Expected Virt, got nil")
		}
	})

	t.Run("ErrorResolvingShell", func(t *testing.T) {
		// Given a Virt with mock components
		_, virt := setup(t)

		// Then the service should be properly initialized
		if virt == nil {
			t.Fatal("Expected Virt, got nil")
		}
	})

	t.Run("ErrorResolvingConfigHandler", func(t *testing.T) {
		// Given a Virt with mock components
		_, virt := setup(t)

		// Then the service should be properly initialized
		if virt == nil {
			t.Fatal("Expected Virt, got nil")
		}
	})
}
