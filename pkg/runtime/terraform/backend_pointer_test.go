package terraform_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBackendPointer_Hold(t *testing.T) {
	const s3Pointer = `{"backend":{"type":"s3","config":{"bucket":"old"}}}`
	const gcsPointer = `{"backend":{"type":"gcs","config":{"bucket":"new"}}}`

	setup := func(t *testing.T) (*shims.Shims, string, func(content string)) {
		t.Helper()
		dir := t.TempDir()
		write := func(content string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte(content), 0o600); err != nil {
				t.Fatalf("Expected to write the pointer, got %v", err)
			}
		}
		return shims.NewShims(), dir, write
	}
	pointerType := func(t *testing.T, fs *shims.Shims, dir string) string {
		t.Helper()
		pointer, err := terraform.ReadBackendPointer(fs, dir)
		if err != nil {
			t.Fatalf("Expected to read the pointer, got %v", err)
		}
		return pointer.Type
	}

	t.Run("RestoresThePointerFromBeforeTheMove", func(t *testing.T) {
		// Given a held s3 pointer that terraform replaced with a gcs pointer
		fs, dir, write := setup(t)
		write(s3Pointer)
		if err := terraform.HoldBackendPointer(fs, dir); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		write(gcsPointer)

		// Then the held directory has the pointer and the providers that terraform output needs
		held, err := terraform.HeldPointerDir(fs, dir)
		if err != nil || pointerType(t, fs, held) != "s3" {
			t.Errorf("Expected a held s3 pointer, got %q, %v", held, err)
		}
		if target, err := os.Readlink(filepath.Join(held, "providers")); err == nil && target != filepath.Join("..", "providers") {
			t.Errorf("Expected a link to the providers, got %q", target)
		} else if err != nil && runtime.GOOS != "windows" {
			t.Errorf("Expected a link to the providers, got %v", err)
		}

		// When the pointer is restored
		if err := terraform.RestoreBackendPointer(fs, dir); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it names s3, and a later restore changes nothing
		if got := pointerType(t, fs, dir); got != "s3" {
			t.Errorf("Expected s3, got %q", got)
		}
		write(gcsPointer)
		if err := terraform.RestoreBackendPointer(fs, dir); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := pointerType(t, fs, dir); got != "gcs" {
			t.Errorf("Expected the second restore to keep gcs, got %q", got)
		}
	})

	t.Run("KeepsTheNewPointerAfterARelease", func(t *testing.T) {
		// Given a held s3 pointer and a new gcs pointer
		fs, dir, write := setup(t)
		write(s3Pointer)
		if err := terraform.HoldBackendPointer(fs, dir); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		write(gcsPointer)

		// When the hold is released before a restore
		if err := terraform.ReleaseBackendPointer(fs, dir); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if err := terraform.RestoreBackendPointer(fs, dir); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the pointer names gcs
		if got := pointerType(t, fs, dir); got != "gcs" {
			t.Errorf("Expected gcs, got %q", got)
		}
	})

	t.Run("DoesNothingWithNoPointer", func(t *testing.T) {
		// Given a component that never ran init
		fs, dir, _ := setup(t)

		// When each function runs
		// Then none returns an error
		if err := errors.Join(
			terraform.HoldBackendPointer(fs, dir),
			terraform.RestoreBackendPointer(fs, dir),
			terraform.ReleaseBackendPointer(fs, dir),
		); err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if got := pointerType(t, fs, dir); got != "" {
			t.Errorf("Expected no pointer, got %q", got)
		}
	})

	t.Run("KeepsTheOldHoldWhenTheWriteFails", func(t *testing.T) {
		// Given a disk that refuses writes
		fs, dir, write := setup(t)
		write(s3Pointer)
		fs.WriteFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }

		// When the pointer is held
		err := terraform.HoldBackendPointer(fs, dir)

		// Then it returns an error and leaves nothing to restore
		if err == nil {
			t.Fatal("Expected an error")
		}
		write(gcsPointer)
		if err := terraform.RestoreBackendPointer(fs, dir); err != nil || pointerType(t, fs, dir) != "gcs" {
			t.Errorf("Expected no held pointer, got %v", err)
		}
	})
}

func TestPendingMoveSource(t *testing.T) {
	for _, tc := range []struct {
		name, pointer, to string
		hasLocal          bool
		want              string
	}{
		{"RemotePointer", "s3", "gcs", false, "s3"},
		{"RemoteToLocal", "kubernetes", "local", false, "kubernetes"},
		{"LocalPointerWithState", "local", "s3", true, "local"},
		{"NoPointerWithState", "", "s3", true, "local"},
		{"LocalPointerWithNoState", "local", "s3", false, ""},
		{"SameBackend", "s3", "s3", true, ""},
		{"NoneConfigured", "s3", "none", true, ""},
		{"NonePointer", "none", "s3", true, ""},
		{"NoPointerOnLocal", "", "local", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// When the source of a pending move is read
			got, err := terraform.PendingMoveSource(tc.pointer, tc.to, func() (bool, error) { return tc.hasLocal, nil })

			// Then it is the backend that holds the state
			if err != nil || got != tc.want {
				t.Errorf("Expected %q, got %q, %v", tc.want, got, err)
			}
		})
	}

	t.Run("ReturnsTheLocalReadError", func(t *testing.T) {
		// Given a local state file that can't be read
		broken := errors.New("broken")

		// When the source is read
		_, err := terraform.PendingMoveSource("local", "s3", func() (bool, error) { return false, broken })

		// Then the error comes back
		if !errors.Is(err, broken) {
			t.Errorf("Expected the read error, got %v", err)
		}
	})
}

func TestBackendPointer_Drift(t *testing.T) {
	pointer := terraform.BackendPointer{Type: "s3", Config: map[string]any{
		"bucket": "old", "key": "a/terraform.tfstate", "profile": "dev", "use_path_style": true, "max_retries": float64(3),
	}}
	kubernetes := terraform.BackendPointer{Type: "kubernetes", Config: map[string]any{"namespace": nil, "config_path": "/c/kube"}}
	for _, tc := range []struct {
		name               string
		pointer            terraform.BackendPointer
		args               []string
		location, settings bool
	}{
		{"Same", pointer, []string{"-backend-config=bucket=old", "-backend-config=use_path_style=true", "-backend-config=max_retries=3"}, false, false},
		{"Bucket", pointer, []string{"-backend-config=bucket=new"}, true, false},
		{"Profile", pointer, []string{"-backend-config=profile=prod"}, false, true},
		{"BucketAndProfile", pointer, []string{"-backend-config=bucket=new", "-backend-config=profile=prod"}, true, true},
		{"RepeatedField", pointer, []string{"-backend-config=bucket=new", "-backend-config=bucket=other"}, false, false},
		{"NestedField", pointer, []string{"-backend-config=endpoints.s3=x"}, false, false},
		{"DefaultNamespace", kubernetes, []string{"-backend-config=namespace=default"}, false, false},
		{"Namespace", kubernetes, []string{"-backend-config=namespace=moved"}, true, false},
		{"RelativePath", kubernetes, []string{"-backend-config=config_path=../kube"}, false, false},
		{"UnknownType", terraform.BackendPointer{Type: "consul"}, []string{"-backend-config=path=x"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// When the pointer is compared with the arguments
			location, settings := tc.pointer.Drift(tc.args, "/c/module")

			// Then it tells a new place from a new setting
			if location != tc.location || settings != tc.settings {
				t.Errorf("Expected %v, %v, got %v, %v", tc.location, tc.settings, location, settings)
			}
		})
	}
}
