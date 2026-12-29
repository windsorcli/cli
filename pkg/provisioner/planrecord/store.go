// The Store reads and writes the plan record file of one context.
// It provides Load, Save, and Delete.
// Only the owner can read the file, because it names resources and sources.
// Save replaces the file in one step, so a reader never sees a partial record.

package planrecord

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

const (
	// Filename is the name of the record file in the scratch directory of the context.
	Filename        = "plan.json"
	fileMode        = 0o600
	directoryMode   = 0o755
	planAgainAdvice = "Run windsor plan again."
)

// =============================================================================
// Types
// =============================================================================

// Store holds the location of the record file.
type Store struct {
	directory string
	shims     *shims.Shims
}

// =============================================================================
// Constructor
// =============================================================================

// NewStore returns the store for the scratch directory of a context.
func NewStore(directory string, systemShims *shims.Shims) *Store {
	return &Store{directory: directory, shims: systemShims}
}

// =============================================================================
// Public Methods
// =============================================================================

// Load returns the saved record, or nil when there is no record.
// A record with another format version comes back with only its version.
func (s *Store) Load() (*Record, error) {
	if s.directory == "" {
		return nil, nil
	}
	data, err := s.shims.ReadFile(s.path(Filename))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, werror.Wrap(err, "error reading the saved plan")
	}
	var format struct {
		Version int `json:"formatVersion"`
	}
	if err := json.Unmarshal(data, &format); err == nil && format.Version != FormatVersion {
		return &Record{Header: Header{FormatVersion: format.Version}}, nil
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, werror.New("The saved plan is not readable.", planAgainAdvice, err)
	}
	return &record, nil
}

// Save writes the record and replaces the earlier one.
// Two runs at the same time each write their own temporary file, so the last one wins.
func (s *Store) Save(record *Record) error {
	if s.directory == "" {
		return werror.Errorf("the scratch directory of the context is not set")
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return werror.Wrap(err, "error encoding the plan record")
	}
	if err := s.shims.MkdirAll(s.directory, directoryMode); err != nil {
		return werror.Wrap(err, "error creating the directory of the plan record")
	}
	temporary := Filename + "." + strings.ToLower(rand.Text()) + ".tmp"
	if err := s.shims.WriteFile(s.path(temporary), append(data, '\n'), fileMode); err != nil {
		return errors.Join(werror.Wrap(err, "error writing the plan record"), s.remove(temporary))
	}
	if err := s.shims.Rename(s.path(temporary), s.path(Filename)); err != nil {
		return errors.Join(werror.Wrap(err, "error replacing the plan record"), s.remove(temporary))
	}
	return nil
}

// Delete removes the record. It does nothing when there is no record.
func (s *Store) Delete() error {
	if s.directory == "" {
		return nil
	}
	return s.remove(Filename)
}

// =============================================================================
// Private Methods
// =============================================================================

// path returns the location of a file in the scratch directory.
func (s *Store) path(name string) string {
	return filepath.Join(s.directory, name)
}

// remove deletes one file in the scratch directory, and ignores a missing file.
func (s *Store) remove(name string) error {
	if err := s.shims.Remove(s.path(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return werror.Wrap(err, "error deleting the saved plan")
	}
	return nil
}
