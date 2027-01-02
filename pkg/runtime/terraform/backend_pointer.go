// The backend pointer functions read and protect the file that terraform init writes to TF_DATA_DIR.
// They tell which backend holds the state of a component while a state move is not complete.
// They keep a copy of the pointer during a move, so a move that fails or stops can start again.
// They also compare the pointer with the configured backend arguments.

package terraform

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/windsorcli/cli/internal/shims"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// pointerFile is the name of the backend pointer in TF_DATA_DIR.
const pointerFile = "terraform.tfstate"

// heldPointerDir is the directory in TF_DATA_DIR that holds the pointer copy during a state move. The
// copy has the name of a pointer, so terraform can use the directory as its own TF_DATA_DIR.
const heldPointerDir = "windsor-held"

// locationBackendFields lists, for each backend type, the fields that name where a state lives.
// A change of one of them needs a state move. Any other field only tells terraform how to reach the
// same state, so a change of it needs -reconfigure and no copy.
var locationBackendFields = map[string]map[string]bool{
	"kubernetes": {"namespace": true, "secret_suffix": true},
	"s3":         {"bucket": true, "key": true, "region": true, "endpoint": true, "workspace_key_prefix": true},
	"azurerm":    {"storage_account_name": true, "container_name": true, "key": true, "resource_group_name": true, "subscription_id": true, "environment": true, "endpoint": true},
	"gcs":        {"bucket": true, "prefix": true, "storage_custom_endpoint": true},
	"local":      {"path": true, "workspace_dir": true},
}

// =============================================================================
// Types
// =============================================================================

// BackendPointer is the backend that the last terraform init of a component used.
type BackendPointer struct {
	Type   string         `json:"type"`
	Config map[string]any `json:"config"`
}

// =============================================================================
// Helpers
// =============================================================================

// ReadBackendPointer returns the backend pointer in tfDataDir. It's empty when the file is missing
// or does not parse. During a move and after an interrupted one, the pointer in HeldPointerDir is the
// one that names the backend with the state.
func ReadBackendPointer(fs *shims.Shims, tfDataDir string) (BackendPointer, error) {
	data, err := fs.ReadFile(filepath.Join(filepath.FromSlash(tfDataDir), pointerFile))
	if err != nil {
		if os.IsNotExist(err) {
			return BackendPointer{}, nil
		}
		return BackendPointer{}, werror.Wrap(err, "error reading backend pointer")
	}
	var file struct {
		Backend BackendPointer `json:"backend"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return BackendPointer{}, nil
	}
	return file.Backend, nil
}

// HeldPointerDir returns the directory with the held pointer in tfDataDir, or "" when no pointer is
// held. Read that pointer and leave the files alone when the move can belong to another process.
func HeldPointerDir(fs *shims.Shims, tfDataDir string) (string, error) {
	dir := filepath.Join(filepath.FromSlash(tfDataDir), heldPointerDir)
	if _, err := fs.ReadFile(filepath.Join(dir, pointerFile)); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", werror.Wrap(err, "error reading held backend pointer")
	}
	return dir, nil
}

// HoldBackendPointer copies the backend pointer in tfDataDir to the held pointer file. Terraform
// replaces the pointer before anyone checks the copied state, so call this before -migrate-state.
// The copy gets its final name with a rename, because a partial one would replace a good pointer. The
// directory also links to the providers, which terraform output needs. A failed link is no error.
func HoldBackendPointer(fs *shims.Shims, tfDataDir string) error {
	dir := filepath.FromSlash(tfDataDir)
	data, err := fs.ReadFile(filepath.Join(dir, pointerFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return werror.Wrap(err, "error reading backend pointer")
	}
	if err := fs.MkdirAll(filepath.Join(dir, heldPointerDir), 0o755); err != nil {
		return werror.Wrap(err, "error saving backend pointer")
	}
	held := filepath.Join(dir, heldPointerDir, pointerFile)
	if err := fs.WriteFile(held+".tmp", data, 0o600); err != nil {
		return werror.Wrap(err, "error saving backend pointer")
	}
	if err := fs.Rename(held+".tmp", held); err != nil {
		return werror.Wrap(err, "error saving backend pointer")
	}
	_ = fs.Symlink(filepath.Join("..", "providers"), filepath.Join(dir, heldPointerDir, "providers"))
	return nil
}

// RestoreBackendPointer puts the held pointer in tfDataDir back, so the next apply moves the state
// again. It does nothing when no pointer is held.
func RestoreBackendPointer(fs *shims.Shims, tfDataDir string) error {
	dir := filepath.FromSlash(tfDataDir)
	err := fs.Rename(filepath.Join(dir, heldPointerDir, pointerFile), filepath.Join(dir, pointerFile))
	if err != nil && !os.IsNotExist(err) {
		return werror.Wrap(err, "error restoring backend pointer")
	}
	return nil
}

// ReleaseBackendPointer removes the held pointer in tfDataDir. Call it only after the copied state
// matches its source, because nothing else records that the move still has to finish.
func ReleaseBackendPointer(fs *shims.Shims, tfDataDir string) error {
	err := fs.Remove(filepath.Join(filepath.FromSlash(tfDataDir), heldPointerDir, pointerFile))
	if err != nil && !os.IsNotExist(err) {
		return werror.Wrap(err, "error removing held backend pointer")
	}
	return nil
}

// PendingMoveSource returns the backend type that holds the state of a component when it isn't to,
// or "" when no move is pending. A local or missing pointer counts only when hasLocal finds
// resources, because terraform test leaves a local pointer too. The none type never takes part.
func PendingMoveSource(pointerType, to string, hasLocal func() (bool, error)) (string, error) {
	if to == "none" || pointerType == to || pointerType == "none" {
		return "", nil
	}
	if pointerType != "" && pointerType != "local" {
		return pointerType, nil
	}
	if to == "local" {
		return "", nil
	}
	found, err := hasLocal()
	if err != nil || !found {
		return "", err
	}
	return "local", nil
}

// Drift compares the pointer with the -backend-config arguments in initArgs. location means that the
// state lives elsewhere and needs a move. settings means that only the access to it changed. It sees
// only top-level fields that the arguments set once, so a change in a backend.tfvars file is not found.
func (b BackendPointer) Drift(initArgs []string, componentDir string) (location, settings bool) {
	locationFields, known := locationBackendFields[b.Type]
	if !known {
		return false, false
	}
	counts := map[string]int{}
	values := map[string]string{}
	for _, arg := range initArgs {
		setting, isBackendConfig := strings.CutPrefix(arg, "-backend-config=")
		field, value, hasValue := strings.Cut(setting, "=")
		if !isBackendConfig || !hasValue || strings.Contains(field, ".") {
			continue
		}
		counts[field]++
		values[field] = value
	}
	for field, value := range values {
		if counts[field] != 1 || b.hasValue(field, value, componentDir) {
			continue
		}
		if locationFields[field] {
			location = true
		} else {
			settings = true
		}
	}
	return location, settings
}

// hasValue reports whether a pointer field equals a -backend-config value. Terraform resolves a
// relative path from the component directory. A list or a map counts as equal, because the arguments
// can't express one.
func (b BackendPointer) hasValue(field, value, componentDir string) bool {
	switch current := b.Config[field].(type) {
	case nil:
		return b.Type == "kubernetes" && field == "namespace" && value == "default"
	case string:
		return sameBackendValue(current, value, componentDir)
	case bool:
		return strconv.FormatBool(current) == value
	case float64:
		return strconv.FormatFloat(current, 'f', -1, 64) == value
	}
	return true
}

// sameBackendValue reports whether a backend-config value from the pointer equals one from the args.
// Equal strings match. Two paths also match when they resolve to the same absolute path from dir.
func sameBackendValue(pointerValue, argValue, dir string) bool {
	if pointerValue == argValue {
		return true
	}
	if strings.HasPrefix(pointerValue, "~") || strings.HasPrefix(argValue, "~") {
		return false
	}
	resolve := func(value string) string {
		value = filepath.ToSlash(value)
		if filepath.IsAbs(value) || path.IsAbs(value) {
			return path.Clean(value)
		}
		return path.Join(filepath.ToSlash(dir), value)
	}
	return resolve(pointerValue) == resolve(argValue)
}
