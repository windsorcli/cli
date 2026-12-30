// The address is the parsed form of an image address without the oci:// scheme.
// It splits an address into the registry, the repository, the tag, and the digest.
// ParseOCIRef, ParseOCIReference, and ParseRegistryURL share it and apply their own rules.
// It does not validate the parts.
package artifact

import "strings"

// =============================================================================
// Types
// =============================================================================

// imageAddress holds the parts of an image address.
type imageAddress struct {
	registry    string
	repository  string
	tag         string
	digest      string
	hasRegistry bool
}

// =============================================================================
// Helpers
// =============================================================================

// parseImageAddress splits ref at the first "/", at the last ":" after it, and at "@sha256:".
// A port in the registry is therefore not a tag. Without a "/", the whole ref is the repository.
// A ":" at the end of the repository is not a tag separator.
func parseImageAddress(ref string) imageAddress {
	var address imageAddress
	if at := strings.Index(ref, "@sha256:"); at >= 0 {
		ref, address.digest = ref[:at], ref[at+1:]
	}

	address.registry, address.repository, address.hasRegistry = strings.Cut(ref, "/")
	if !address.hasRegistry {
		address.registry, address.repository = "", ref
	}

	if colon := strings.LastIndex(address.repository, ":"); colon >= 0 && colon < len(address.repository)-1 {
		address.repository, address.tag = address.repository[:colon], address.repository[colon+1:]
	}
	return address
}

// version returns the digest if the address has one, and the tag if it does not.
func (i imageAddress) version() string {
	if i.digest != "" {
		return i.digest
	}
	return i.tag
}

// namesRegistry reports whether the first part of the address is a registry with a port or localhost.
func (i imageAddress) namesRegistry() bool {
	return i.registry == "localhost" || strings.Contains(i.registry, ":")
}
