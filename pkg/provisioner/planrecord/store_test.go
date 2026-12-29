package planrecord_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/pkg/provisioner/planrecord"
)

// =============================================================================
// Test Setup
// =============================================================================

// newSavedRecord returns a record with one Terraform component.
func newSavedRecord() *planrecord.Record {
	return &planrecord.Record{
		Header: planrecord.Header{
			FormatVersion: planrecord.FormatVersion,
			Context:       "local",
			Scope:         planrecord.Scope{Kind: planrecord.ScopeAll},
			Time:          time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			CLIVersion:    "v1.2.3",
		},
		Salt:      "c2FsdA==",
		Terraform: []planrecord.Component{{ID: "cluster", Result: planrecord.ResultFinal}},
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestStore_Save(t *testing.T) {
	t.Run("WritesAPrivateFileThatLoadReturns", func(t *testing.T) {
		// Given a directory that does not exist
		directory := filepath.Join(t.TempDir(), "contexts", "local")
		store := planrecord.NewStore(directory, shims.NewShims())

		// When the store saves a record
		if err := store.Save(newSavedRecord()); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// Then the file is private and Load returns the same record
		info, err := os.Stat(filepath.Join(directory, planrecord.Filename))
		if err != nil {
			t.Fatalf("expected the record file, got %v", err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("expected mode 0600, got %o", info.Mode().Perm())
		}
		loaded, err := store.Load()
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if loaded.Context != "local" || loaded.CLIVersion != "v1.2.3" || len(loaded.Terraform) != 1 {
			t.Errorf("expected the saved record, got %+v", loaded)
		}
	})

	t.Run("GivesPrivateModeToARecordThatOthersCanRead", func(t *testing.T) {
		// Given an earlier record file with mode 0644
		directory := t.TempDir()
		path := filepath.Join(directory, planrecord.Filename)
		if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}

		// When the store saves a record
		if err := planrecord.NewStore(directory, shims.NewShims()).Save(newSavedRecord()); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// Then the file is private and no other file is in the directory
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("expected mode 0600, got %o", info.Mode().Perm())
		}
		if entries, _ := os.ReadDir(directory); len(entries) != 1 {
			t.Errorf("expected one file, got %v", entries)
		}
	})

	t.Run("ReturnsErrorWithNoDirectory", func(t *testing.T) {
		// Given a store with no directory
		store := planrecord.NewStore("", shims.NewShims())

		// When the store saves a record
		err := store.Save(newSavedRecord())

		// Then Save returns an error
		if err == nil {
			t.Error("expected an error, got nil")
		}
	})

	for name, breakShim := range map[string]func(*shims.Shims, error){
		"ReturnsErrorWhenMkdirFails": func(s *shims.Shims, err error) {
			s.MkdirAll = func(string, os.FileMode) error { return err }
		},
		"ReturnsErrorWhenWriteFails": func(s *shims.Shims, err error) {
			s.WriteFile = func(string, []byte, os.FileMode) error { return err }
		},
		"ReturnsErrorWhenRenameFails": func(s *shims.Shims, err error) {
			s.Rename = func(string, string) error { return err }
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a file operation that fails
			directory := t.TempDir()
			broken := errors.New("disk is full")
			storeShims := shims.NewShims()
			breakShim(storeShims, broken)

			// When the store saves a record
			err := planrecord.NewStore(directory, storeShims).Save(newSavedRecord())

			// Then Save returns the cause and leaves no file
			if !errors.Is(err, broken) {
				t.Errorf("expected %v, got %v", broken, err)
			}
			if entries, _ := os.ReadDir(directory); len(entries) != 0 {
				t.Errorf("expected no files, got %v", entries)
			}
		})
	}
}

func TestStore_Load(t *testing.T) {
	t.Run("ReturnsNilWithNoRecord", func(t *testing.T) {
		// Given an empty directory
		store := planrecord.NewStore(t.TempDir(), shims.NewShims())

		// When the store loads the record
		record, err := store.Load()

		// Then there is no record and no error
		if record != nil || err != nil {
			t.Errorf("expected nil and no error, got %v and %v", record, err)
		}
	})

	t.Run("ReturnsNilWithNoDirectory", func(t *testing.T) {
		// Given a store with no directory
		store := planrecord.NewStore("", shims.NewShims())

		// When the store loads the record
		record, err := store.Load()

		// Then there is no record and no error
		if record != nil || err != nil {
			t.Errorf("expected nil and no error, got %v and %v", record, err)
		}
	})

	t.Run("KeepsOnlyTheVersionOfAnotherFormat", func(t *testing.T) {
		// Given a record with another format version
		directory := t.TempDir()
		data := []byte(`{"formatVersion": 99, "context": "local", "terraform": "text"}`)
		if err := os.WriteFile(filepath.Join(directory, planrecord.Filename), data, 0o600); err != nil {
			t.Fatal(err)
		}

		// When the store loads the record
		record, err := planrecord.NewStore(directory, shims.NewShims()).Load()

		// Then the record has only the format version
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if record.FormatVersion != 99 || record.Context != "" {
			t.Errorf("expected only format version 99, got %+v", record)
		}
	})

	t.Run("ReturnsErrorForInvalidJSON", func(t *testing.T) {
		// Given a record file that is not JSON
		directory := t.TempDir()
		if err := os.WriteFile(filepath.Join(directory, planrecord.Filename), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}

		// When the store loads the record
		_, err := planrecord.NewStore(directory, shims.NewShims()).Load()

		// Then Load returns an error
		if err == nil {
			t.Error("expected an error, got nil")
		}
	})

	t.Run("ReturnsErrorWhenReadFails", func(t *testing.T) {
		// Given a file that the store cannot read
		storeShims := shims.NewShims()
		storeShims.ReadFile = func(string) ([]byte, error) { return nil, fs.ErrPermission }

		// When the store loads the record
		_, err := planrecord.NewStore(t.TempDir(), storeShims).Load()

		// Then Load returns the cause
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("expected %v, got %v", fs.ErrPermission, err)
		}
	})
}

func TestStore_Delete(t *testing.T) {
	t.Run("RemovesTheRecord", func(t *testing.T) {
		// Given a saved record
		store := planrecord.NewStore(t.TempDir(), shims.NewShims())
		if err := store.Save(newSavedRecord()); err != nil {
			t.Fatal(err)
		}

		// When the store deletes the record
		if err := store.Delete(); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// Then Load returns no record
		if record, _ := store.Load(); record != nil {
			t.Errorf("expected no record, got %+v", record)
		}
	})

	t.Run("AcceptsAMissingRecordAndAMissingDirectory", func(t *testing.T) {
		// Given a store with no record and a store with no directory
		empty := planrecord.NewStore(t.TempDir(), shims.NewShims())
		unset := planrecord.NewStore("", shims.NewShims())

		// When each store deletes the record
		err := errors.Join(empty.Delete(), unset.Delete())

		// Then there is no error
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("ReturnsErrorWhenRemoveFails", func(t *testing.T) {
		// Given a file that the store cannot remove
		storeShims := shims.NewShims()
		storeShims.Remove = func(string) error { return fs.ErrPermission }

		// When the store deletes the record
		err := planrecord.NewStore(t.TempDir(), storeShims).Delete()

		// Then Delete returns the cause
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("expected %v, got %v", fs.ErrPermission, err)
		}
	})
}
