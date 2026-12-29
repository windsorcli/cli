// The source reference functions make the text that names a source in a plan record.
// They remove each part of a URL that can hold a credential.
// A record holds these texts in plain form, so a URL that they cannot read becomes a label.
// The ref in the query stays, because it selects the version of the source.

package planrecord

import (
	"net/url"
	"strings"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
)

// =============================================================================
// Constants
// =============================================================================

const digestSeparator = "@sha256:"

// =============================================================================
// Helpers
// =============================================================================

// sourceReference returns the URL and the ref of a source, without the credentials in the URL.
func sourceReference(source blueprintv1alpha1.Source) string {
	reference := withoutCredentials(source.Url)
	for _, ref := range []string{source.Ref.Commit, source.Ref.SemVer, source.Ref.Tag, source.Ref.Branch} {
		if ref != "" {
			return reference + "?ref=" + ref
		}
	}
	return reference
}

// sourceDigest returns the digest that pins a source, or "" when the source has none.
func sourceDigest(source blueprintv1alpha1.Source) string {
	if source.Digest != "" {
		return source.Digest
	}
	_, pinned, ok := strings.Cut(source.Url, digestSeparator)
	if !ok {
		return ""
	}
	if end := strings.IndexFunc(pinned, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) }); end >= 0 {
		pinned = pinned[:end]
	}
	return "sha256:" + pinned
}

// withoutCredentials returns a module address without user information, a fragment, or a query.
// It keeps the ref of the query and a forced getter such as "git::". A local path stays the same.
func withoutCredentials(address string) string {
	getter, rest := "", address
	if before, after, ok := strings.Cut(address, "::"); ok && !strings.Contains(before, "/") {
		getter, rest = before+"::", after
	}
	if strings.HasPrefix(rest, ".") || strings.HasPrefix(rest, "/") {
		return address
	}
	if !strings.Contains(rest, "://") {
		return getter + schemelessWithoutCredentials(rest)
	}
	parsed, err := url.Parse(rest)
	if err != nil {
		return getter + redactedValueLabel
	}
	query := parsed.RawQuery
	parsed.User, parsed.RawQuery, parsed.ForceQuery, parsed.Fragment, parsed.RawFragment = nil, "", false, "", ""
	return getter + parsed.String() + refQuery(query)
}

// schemelessWithoutCredentials removes the credentials from an address such as "user@host:path".
func schemelessWithoutCredentials(address string) string {
	base, query, _ := strings.Cut(address, "?")
	base, _, _ = strings.Cut(base, "#")
	location, digest, pinned := strings.Cut(base, digestSeparator)
	location = location[strings.LastIndex(location, "@")+1:]
	if pinned {
		location += digestSeparator + digest
	}
	return location + refQuery(query)
}

// refQuery returns the query string with only its ref, or "" when it has no ref.
func refQuery(query string) string {
	values, _ := url.ParseQuery(query)
	if ref := values.Get("ref"); ref != "" {
		return "?ref=" + ref
	}
	return ""
}
