// The outcomev1 package holds schema version 1 of the files that windsor reads and writes with --from.
// A caller that runs windsor in a cluster writes the input files and reads the outcome document.
// It has the types, the digests, and the JSON Schema files. It has no logic of the plan or the apply.

package outcomev1

import (
	"cmp"
	"slices"
)

// =============================================================================
// Constants
// =============================================================================

// SchemaVersion is the version of the input files and of the outcome document.
const SchemaVersion = 1

// DefaultGitopsNamespace is the namespace of Flux when the input names none.
const DefaultGitopsNamespace = "system-gitops"

// Commands of a document.
const (
	CommandPlan  = "plan"
	CommandApply = "apply"
)

// Results of a document.
const (
	ResultSucceeded = "Succeeded"
	ResultFailed    = "Failed"
)

// Classes of an error. A later release can add a class.
const (
	ClassInputInvalid        = "InputInvalid"
	ClassClusterUnavailable  = "ClusterUnavailable"
	ClassClusterForbidden    = "ClusterForbidden"
	ClassRegistryUnavailable = "RegistryUnavailable"
	ClassRegistryDenied      = "RegistryDenied"
	ClassSourceNotFound      = "SourceNotFound"
	ClassPlanDiffers         = "PlanDiffers"
	ClassWriteRefused        = "WriteRefused"
	ClassNotReady            = "NotReady"
	ClassStopped             = "Stopped"
	ClassInternal            = "Internal"
)

// Actions of a change. ActionUnknown is a write of an object that windsor is not permitted to read.
const (
	ActionCreate  = "create"
	ActionChange  = "change"
	ActionDelete  = "delete"
	ActionUnknown = "unknown"
)

// Writers of a change.
const (
	ByWindsor = "windsor"
	ByFlux    = "flux"
)

// Statuses of the delete list of a Kustomization.
const (
	DeletesKnown      = "known"
	DeletesUnknown    = "unknown"
	DeletesNotChecked = "notChecked"
)

// Reasons for a delete list that is not known.
const (
	ReasonBuildFailed      = "BuildFailed"
	ReasonInventoryMissing = "InventoryMissing"
	ReasonGitSource        = "GitSource"
)

// ReasonNotObserved is the health reason when Flux has not reported on the generation that windsor wrote.
const ReasonNotObserved = "NotObserved"

// Types of a source.
const (
	SourceOCI = "OCI"
	SourceGit = "Git"
)

// =============================================================================
// Types
// =============================================================================

// Document is the outcome document of one plan or one apply.
type Document struct {
	SchemaVersion  int             `json:"schemaVersion"`
	Command        string          `json:"command"`
	WindsorVersion string          `json:"windsorVersion"`
	Context        *Context        `json:"context,omitempty"`
	StartedAt      string          `json:"startedAt"`
	FinishedAt     string          `json:"finishedAt"`
	Result         string          `json:"result"`
	Error          *Error          `json:"error,omitempty"`
	ClusterChanged *bool           `json:"clusterChanged,omitempty"`
	InputDigest    string          `json:"inputDigest,omitempty"`
	PlanDigest     string          `json:"planDigest,omitempty"`
	Sources        []Source        `json:"sources,omitzero"`
	Counts         *Counts         `json:"counts,omitempty"`
	Changes        []Change        `json:"changes,omitzero"`
	Kustomizations []Kustomization `json:"kustomizations,omitzero"`
	Orphans        []ObjectName    `json:"orphans,omitzero"`
}

// Context names the windsor context of the input.
type Context struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

// Error says why a command failed. Message is one sentence without a secret value.
type Error struct {
	Class     string  `json:"class"`
	Message   string  `json:"message"`
	Retryable bool    `json:"retryable"`
	Object    *Object `json:"object,omitempty"`
}

// Object names one object of the cluster. Group is empty for the core group.
type Object struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// Source is one source of the blueprint, with the digest that windsor used.
type Source struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	URL    string `json:"url"`
	Digest string `json:"digest,omitempty"`
	Ref    string `json:"ref,omitempty"`
}

// Counts holds the number of changes for each action.
type Counts struct {
	Create  int `json:"create"`
	Change  int `json:"change"`
	Delete  int `json:"delete"`
	Unknown int `json:"unknown"`
}

// Change is one object that windsor writes or deletes, or that Flux deletes. Applied is set only by an
// apply, on a change by windsor.
type Change struct {
	Action        string `json:"action"`
	By            string `json:"by"`
	Group         string `json:"group"`
	Kind          string `json:"kind"`
	Namespace     string `json:"namespace,omitempty"`
	Name          string `json:"name"`
	Kustomization string `json:"kustomization,omitempty"`
	Recreate      bool   `json:"recreate,omitempty"`
	Cascades      bool   `json:"cascades,omitempty"`
	Applied       *bool  `json:"applied,omitempty"`
}

// Kustomization is one Kustomization of the input, or one that the command removes.
type Kustomization struct {
	Name            string  `json:"name"`
	Namespace       string  `json:"namespace"`
	Deletes         Deletes `json:"deletes"`
	InventoryDigest string  `json:"inventoryDigest,omitempty"`
	Force           bool    `json:"force,omitempty"`
	Health          *Health `json:"health,omitempty"`
}

// Deletes says whether windsor knows the objects that Flux deletes for a Kustomization.
type Deletes struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Health is the Ready condition of a Kustomization at the end of an apply.
type Health struct {
	Ready   string `json:"ready"`
	Reason  string `json:"reason"`
	Message string `json:"message,omitempty"`
}

// ObjectName names one object of a known kind.
type ObjectName struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// =============================================================================
// Public Methods
// =============================================================================

// Retryable reports whether a new run with the same input can succeed after an error of class.
func Retryable(class string) bool {
	switch class {
	case ClassClusterUnavailable, ClassRegistryUnavailable, ClassStopped:
		return true
	}
	return false
}

// CascadesOnDelete reports whether the delete of an object removes other objects that the change list
// does not name. A nested Kustomization counts only when Flux deletes it, because windsor lists the
// objects of a Kustomization that it deletes.
func CascadesOnDelete(by, group, kind string) bool {
	switch {
	case group == "" && kind == "Namespace":
		return true
	case group == "apiextensions.k8s.io" && kind == "CustomResourceDefinition":
		return true
	case group == "helm.toolkit.fluxcd.io" && kind == "HelmRelease":
		return true
	case by == ByFlux && group == "kustomize.toolkit.fluxcd.io" && kind == "Kustomization":
		return true
	}
	return false
}

// SortChanges puts changes in the order of the document and of the plan digest.
func SortChanges(changes []Change) {
	slices.SortFunc(changes, func(a, b Change) int {
		return cmp.Or(
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Group, b.Group),
			cmp.Compare(a.Namespace, b.Namespace),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Action, b.Action),
			cmp.Compare(a.By, b.By),
			cmp.Compare(a.Kustomization, b.Kustomization),
		)
	})
}

// CountChanges returns the number of changes for each action.
func CountChanges(changes []Change) Counts {
	var counts Counts
	for _, change := range changes {
		switch change.Action {
		case ActionCreate:
			counts.Create++
		case ActionChange:
			counts.Change++
		case ActionDelete:
			counts.Delete++
		case ActionUnknown:
			counts.Unknown++
		}
	}
	return counts
}
