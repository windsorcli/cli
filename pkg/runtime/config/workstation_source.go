package config

import (
	"path/filepath"

	"github.com/windsorcli/cli/internal/werror"
)

// Reads and writes .windsor/contexts/<context>/workstation.yaml, the system-managed state kept
// apart from user-authored values.

// =============================================================================
// Types
// =============================================================================

// workstationStateManagedKeys are the top-level keys that always live in workstation.yaml.
var workstationStateManagedKeys = []string{"workstation"}

// workstationSource reads and writes workstation state.
type workstationSource struct {
	shims  *Shims
	policy *persistencePolicy
}

// =============================================================================
// Constructor
// =============================================================================

// newWorkstationSource returns a workstationSource.
func newWorkstationSource(shims *Shims, policy *persistencePolicy) *workstationSource {
	if shims == nil {
		shims = NewShims()
	}
	if policy == nil {
		policy = newPersistencePolicy()
	}

	return &workstationSource{
		shims:  shims,
		policy: policy,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// StatePath returns the path of the context's workstation.yaml.
func (s *workstationSource) StatePath(projectRoot, contextName string) string {
	return filepath.Join(projectRoot, ".windsor", "contexts", contextName, "workstation.yaml")
}

// Load reads the context's workstation state. A file that can't be statted counts as missing.
func (s *workstationSource) Load(projectRoot, contextName string) (map[string]any, bool, error) {
	statePath := s.StatePath(projectRoot, contextName)
	if _, err := s.shims.Stat(statePath); err != nil {
		return nil, false, nil
	}

	fileData, err := s.shims.ReadFile(statePath)
	if err != nil {
		return nil, false, werror.Wrap(err, "error reading workstation state")
	}

	var wsState map[string]any
	if err := s.shims.YamlUnmarshal(fileData, &wsState); err != nil {
		return nil, false, werror.Wrap(err, "error unmarshalling workstation state")
	}

	return wsState, true, nil
}

// Save writes the policy's workstation share of data, or deletes the file if that share is empty.
func (s *workstationSource) Save(projectRoot, contextName string, data map[string]any, input persistencePolicyInput) error {
	statePath := s.StatePath(projectRoot, contextName)
	stateDir := filepath.Dir(statePath)
	if err := s.shims.MkdirAll(stateDir, 0755); err != nil {
		return werror.Wrap(err, "error creating workstation state directory")
	}

	partition := s.policy.Partition(data, input)
	if len(partition.Workstation) == 0 {
		return s.Delete(projectRoot, contextName)
	}

	marshaled, err := s.shims.YamlMarshal(partition.Workstation)
	if err != nil {
		return werror.Wrap(err, "error marshalling workstation state")
	}
	if err := s.shims.WriteFile(statePath, marshaled, 0644); err != nil {
		return werror.Wrap(err, "error writing workstation state")
	}

	return nil
}

// Delete removes the context's workstation state, if there is any.
func (s *workstationSource) Delete(projectRoot, contextName string) error {
	statePath := s.StatePath(projectRoot, contextName)
	if _, err := s.shims.Stat(statePath); err == nil {
		if err := s.shims.RemoveAll(statePath); err != nil {
			return werror.Wrap(err, "error removing workstation state")
		}
	}

	return nil
}
