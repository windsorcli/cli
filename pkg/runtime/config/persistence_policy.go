package config

// The persistence policy decides which values go to values.yaml and which to workstation.yaml.

// =============================================================================
// Types
// =============================================================================

// persistencePolicyInput is what the policy needs to know about the context.
type persistencePolicyInput struct {
	IsDevMode          bool
	WorkstationRuntime string
}

// persistencePartition holds the values bound for each file.
type persistencePartition struct {
	Values      map[string]any
	Workstation map[string]any
}

// persistencePolicy splits config data between the two files.
type persistencePolicy struct{}

// =============================================================================
// Constructor
// =============================================================================

// newPersistencePolicy returns a persistencePolicy.
func newPersistencePolicy() *persistencePolicy {
	return &persistencePolicy{}
}

// =============================================================================
// Public Methods
// =============================================================================

// Partition moves the workstation block, and platform in dev or workstation contexts, into the
// workstation map. network stays in values; its cidr_block is also copied to workstation.
func (p *persistencePolicy) Partition(data map[string]any, input persistencePolicyInput) persistencePartition {
	values := make(map[string]any, len(data))
	workstation := make(map[string]any)

	persistPlatform := p.shouldPersistPlatform(input)
	persistNetwork := p.shouldPersistNetwork(input)
	for key, value := range data {
		if p.isWorkstationManagedKey(key) {
			workstation[key] = value
			continue
		}
		if key == "platform" && persistPlatform {
			workstation[key] = value
			continue
		}
		if key == "network" && persistNetwork {
			if cidrBlock, ok := networkCIDRBlock(value); ok {
				workstation["network"] = map[string]any{"cidr_block": cidrBlock}
			}
		}
		values[key] = value
	}

	return persistencePartition{
		Values:      values,
		Workstation: workstation,
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// shouldPersistPlatform reports whether platform belongs to workstation state.
func (p *persistencePolicy) shouldPersistPlatform(input persistencePolicyInput) bool {
	if input.IsDevMode {
		return true
	}

	return input.WorkstationRuntime != ""
}

// shouldPersistNetwork reports whether network.cidr_block is copied to workstation state. It's the
// platform rule today, kept apart so that changing one doesn't silently change the other.
func (p *persistencePolicy) shouldPersistNetwork(input persistencePolicyInput) bool {
	if input.IsDevMode {
		return true
	}

	return input.WorkstationRuntime != ""
}

// isWorkstationManagedKey reports whether key always lives in workstation.yaml.
func (p *persistencePolicy) isWorkstationManagedKey(key string) bool {
	for _, managedKey := range workstationStateManagedKeys {
		if key == managedKey {
			return true
		}
	}

	return false
}

// networkCIDRBlock returns network's cidr_block, if it has one.
func networkCIDRBlock(value any) (any, bool) {
	network, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	cidrBlock, ok := network["cidr_block"]
	if !ok {
		return nil, false
	}
	return cidrBlock, true
}
