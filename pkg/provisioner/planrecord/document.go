// The plan document is the output of terraform show -json for a plan file.
// It provides the resource changes and the output changes of one component.
// The document can hold sensitive values in plain text, so this file keeps only digests of it.
// A change that apply does not make, such as a read, is not in the result.

package planrecord

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

const (
	actionDelete  = "delete"
	actionReplace = "replace"
	actionNoOp    = "no-op"
	actionRead    = "read"
	actionMove    = "move"
	actionImport  = "import"
)

// =============================================================================
// Private Methods
// =============================================================================

// planChanges returns the changes in a plan document, in address order.
// saved holds the changes of the same component in the saved record.
func (d *digester) planChanges(root map[string]any, saved []Change) ([]Change, error) {
	var changes []Change
	resources, _ := root["resource_changes"].([]any)
	for _, item := range resources {
		resource, _ := item.(map[string]any)
		change, _ := resource["change"].(map[string]any)
		entry, err := d.change(resourceAddress(resource), resourceAction(resource, change), change, saved)
		if err != nil {
			return nil, err
		}
		changes = appendChange(changes, entry)
	}

	outputs, _ := root["output_changes"].(map[string]any)
	for name, item := range outputs {
		change, _ := item.(map[string]any)
		wrapped := map[string]any{"replace_paths": change["replace_paths"]}
		for _, field := range []string{"after", "after_unknown", "after_sensitive", "before_sensitive"} {
			wrapped[field] = map[string]any{"value": change[field]}
		}
		entry, err := d.change("output."+name, changeAction(change), wrapped, saved)
		if err != nil {
			return nil, err
		}
		changes = appendChange(changes, entry)
	}

	return withUniqueAddresses(changes), nil
}

// change returns the record entry of one change.
// The digest covers the address, the planned values, and the attributes that Terraform knows only after apply.
func (d *digester) change(address, action string, change map[string]any, saved []Change) (Change, error) {
	if action == actionNoOp || action == actionRead {
		return Change{Action: action}, nil
	}
	marks := masks{exact: change["after_sensitive"], loose: []any{change["before_sensitive"]}}
	name := d.address(address)
	content := map[string]any{
		"address": name,
		"unknown": (&redaction{digester: d}).apply(change["after_unknown"], marks, ""),
		"replace": (&redaction{digester: d}).replacePaths(change["replace_paths"], marks),
	}
	var candidates []savedDigest
	for _, item := range saved {
		if item.Address == name {
			candidates = append(candidates, savedDigest{digest: item.Digest, hidden: item.Sensitive})
		}
	}
	digest, names, err := matchSaved(candidates, func(hidden []string) (string, []string, error) {
		values := &redaction{digester: d, hidden: hidden}
		content["values"] = values.apply(change["after"], marks, "")
		content["sensitive"] = values.names
		digest, err := d.sum(content)
		return digest, values.names, err
	})
	if err != nil {
		return Change{}, err
	}
	return Change{Address: name, Action: action, Digest: digest, Sensitive: names}, nil
}

// =============================================================================
// Helpers
// =============================================================================

// decodePlan decodes the JSON form of a plan file.
func decodePlan(document []byte) (map[string]any, error) {
	decoded, err := decodeJSON(document)
	if err != nil {
		return nil, err
	}
	root, ok := decoded.(map[string]any)
	if !ok || root["format_version"] == nil {
		return nil, werror.Errorf("the output of terraform show is not a plan document")
	}
	return root, nil
}

// withUniqueAddresses sorts the changes, and adds a number to each address that occurs again.
// Two addresses can be the same after the removal of their secrets.
func withUniqueAddresses(changes []Change) []Change {
	slices.SortFunc(changes, func(a, b Change) int {
		return cmp.Or(cmp.Compare(a.Address, b.Address), cmp.Compare(a.Action, b.Action),
			cmp.Compare(a.Digest, b.Digest))
	})
	count := make(map[string]int, len(changes))
	for i := range changes {
		address := changes[i].Address
		count[address]++
		if count[address] > 1 {
			changes[i].Address = fmt.Sprintf("%s (%d)", address, count[address])
		}
	}
	return changes
}

// appendChange adds an entry unless apply makes no change for it.
func appendChange(changes []Change, entry Change) []Change {
	if entry.Action == actionNoOp || entry.Action == actionRead {
		return changes
	}
	return append(changes, entry)
}

// resourceAddress returns the address of a resource change, with the key of a deposed object.
func resourceAddress(resource map[string]any) string {
	address, _ := resource["address"].(string)
	if deposed, _ := resource["deposed"].(string); deposed != "" {
		return address + " (deposed " + deposed + ")"
	}
	return address
}

// resourceAction returns the action of a resource change.
// An import or a move that changes no attribute still changes the state, so it has its own action.
func resourceAction(resource, change map[string]any) string {
	action := changeAction(change)
	if action != actionNoOp {
		return action
	}
	if change["importing"] != nil {
		return actionImport
	}
	if previous, _ := resource["previous_address"].(string); previous != "" {
		return actionMove
	}
	return action
}

// changeAction returns the one action of a change. Terraform writes a replacement as a delete and a create.
func changeAction(change map[string]any) string {
	items, _ := change["actions"].([]any)
	switch len(items) {
	case 0:
		return actionNoOp
	case 1:
		action, _ := items[0].(string)
		return action
	default:
		return actionReplace
	}
}
