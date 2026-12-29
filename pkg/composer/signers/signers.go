package signers

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/dustin/go-humanize"
	"github.com/goccy/go-yaml"
	"github.com/sigstore/sigstore/pkg/cryptoutils"

	"github.com/windsorcli/cli/internal/werror"
)

// The signers package is a reader of the lists of expected image signers that blueprints publish.
// It provides the rule for an image from the lists of all blueprints in use, and verifies a signature against a rule.
// A blueprint cannot loosen a rule of its source, because two different rules for one image are an error.

// =============================================================================
// Constants
// =============================================================================

// FileName is the name of the signer list in the template directory of a blueprint.
const FileName = "signers.yaml"

// FingerprintPrefix is the start of each key fingerprint.
const FingerprintPrefix = "SHA256:"

// dockerHub is the registry host that image references use for Docker Hub.
const dockerHub = "docker.io"

// sourcesRemedy is the hint for two sources that differ, because no local entry can override a source.
const sourcesRemedy = "Use versions of the two source blueprints that expect the same signer for the image."

// repositoryPattern matches a registry host with a repository path. The path can be empty or end with a slash.
var repositoryPattern = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9]+([._-]+[a-z0-9]+)*)*/?$`)

// =============================================================================
// Types
// =============================================================================

// File is the signer list of one blueprint. A blueprint with no list has no file at Path.
type File struct {
	Blueprint string
	Path      string
}

// Rule is the expected signer of the images that Prefix matches. The longest matching prefix of a list applies.
type Rule struct {
	Prefix          string `yaml:"prefix"`
	Identity        string `yaml:"identity"`
	IdentityRegexp  string `yaml:"identityRegexp"`
	Issuer          string `yaml:"issuer"`
	Key             string `yaml:"key"`
	DigestAlgorithm string `yaml:"digestAlgorithm"`
	Signatures      string `yaml:"signatures"`
	Signed          *bool  `yaml:"signed"`
	Blueprint       string `yaml:"-"`

	pattern *regexp.Regexp
	key     crypto.PublicKey
	hash    crypto.Hash
	expects expectation
}

// Lists holds the rules of each blueprint. The local blueprint is first.
type Lists []list

// Image is one image repository of the inventory. Local is true when the local blueprint names the image.
type Image struct {
	Repository string
	Local      bool
}

// list holds the rules of one blueprint.
type list struct {
	blueprint string
	rules     []*Rule
}

// document is the content of a signer list.
type document struct {
	Signers []*Rule `yaml:"signers"`
}

// expectation is the part of a rule that must be equal in all lists.
type expectation struct {
	identity, identityRegexp, issuer, key, signatures string
	hash                                              crypto.Hash
}

// =============================================================================
// Constructor
// =============================================================================

// Read returns the lists in files. The first file is the list of the local blueprint.
// It fails with every malformed or duplicate entry of all lists, and for a field that it does not know.
func Read(files []File) (Lists, error) {
	lists := make(Lists, 0, len(files))
	var failed []error
	for _, file := range files {
		rules, err := readFile(file)
		if err != nil {
			failed = append(failed, werror.Errorf("the list of blueprint %q:%s", file.Blueprint, indented([]error{err})))
		}
		lists = append(lists, list{blueprint: file.Blueprint, rules: rules})
	}
	if len(failed) > 0 {
		return nil, werror.New("windsor cannot use a signer list:"+indented(failed),
			"Correct the entries in "+FileName+".", nil)
	}
	return lists, nil
}

// =============================================================================
// Public Methods
// =============================================================================

// Find returns the rule for the image repository, or nil when no list has one.
// It fails when two lists expect different signers for the image. It reports two sources that differ first,
// because a change of the local list cannot correct them.
func (l Lists) Find(repository string) (*Rule, error) {
	normalized := normalize(repository)
	var local, source *Rule
	for i, one := range l {
		rule := one.find(normalized)
		switch {
		case rule == nil:
			continue
		case i == 0:
			local = rule
		case source == nil:
			source = rule
		case source.expects != rule.expects:
			return nil, conflict(repository, source, rule, sourcesRemedy)
		}
	}
	if local == nil {
		return source, nil
	}
	if source != nil && local.expects != source.expects {
		return nil, conflict(repository, local, source,
			"Make the two entries equal, or remove the entry from the local "+FileName+".")
	}
	return local, nil
}

// Check compares the lists with the images of the inventory. It fails for a local image that no list has, and for
// an unused entry of the local list. It also fails when two lists differ for an image.
// It returns the number of images that a list covers.
func (l Lists) Check(images []Image) (int, error) {
	if len(images) == 0 {
		return 0, werror.New("the inventory has no images", "Add artifact tags to the image references.", nil)
	}
	covered, sourceConflicts := 0, 0
	used := make(map[*Rule]bool)
	var failed []error
	for _, image := range images {
		if len(l) > 0 {
			used[l[0].find(normalize(image.Repository))] = true
		}
		rule, err := l.Find(image.Repository)
		if err != nil {
			failed = append(failed, err)
			if found := werror.Find(err); found != nil && found.Remediation == sourcesRemedy {
				sourceConflicts++
			}
			continue
		}
		if rule != nil {
			covered++
			continue
		}
		if image.Local {
			failed = append(failed, werror.Errorf("%s: no prefix in a signer list matches this image", image.Repository))
		}
	}
	if len(l) > 0 {
		for _, rule := range l[0].rules {
			if !used[rule] {
				failed = append(failed, werror.Errorf("%s: no image in the inventory uses this prefix", rule.Prefix))
			}
		}
	}
	if len(failed) > 0 {
		remedy := "Correct contexts/_template/" + FileName + "."
		if sourceConflicts == len(failed) {
			remedy = sourcesRemedy
		} else if sourceConflicts > 0 {
			remedy += " " + sourcesRemedy
		}
		return covered, werror.New("the signer lists do not match the images:"+indented(failed), remedy, nil)
	}
	return covered, nil
}

// Unsigned reports whether the publisher does not sign the image.
func (r *Rule) Unsigned() bool {
	return r.Signed != nil && !*r.Signed
}

// String describes the signer that the rule expects.
func (r *Rule) String() string {
	var text string
	switch {
	case r.Unsigned():
		return "no signature"
	case r.key != nil:
		text = "key " + Fingerprint(r.key)
		if r.hash != crypto.SHA256 {
			text += " with " + r.DigestAlgorithm
		}
	case r.Identity != "":
		text = fmt.Sprintf("signer %q from issuer %q", r.Identity, r.Issuer)
	default:
		text = fmt.Sprintf("a signer that matches %q from issuer %q", r.IdentityRegexp, r.Issuer)
	}
	if r.Signatures != "" {
		text += " in " + r.Signatures
	}
	return text
}

// =============================================================================
// Private Methods
// =============================================================================

// find returns the rule with the longest prefix that matches the normalized repository, or nil.
func (l list) find(repository string) *Rule {
	var longest *Rule
	for _, rule := range l.rules {
		if rule.matches(repository) && (longest == nil || len(rule.Prefix) > len(longest.Prefix)) {
			longest = rule
		}
	}
	return longest
}

// matches reports whether the rule applies to the normalized repository.
// A prefix that ends with a slash matches every path below it, and another prefix matches one repository.
func (r *Rule) matches(repository string) bool {
	if strings.HasSuffix(r.Prefix, "/") {
		return strings.HasPrefix(repository, r.Prefix)
	}
	return repository == r.Prefix
}

// prepare checks the fields of the rule, normalizes its repositories, and parses its key and its pattern.
func (r *Rule) prepare() error {
	prefix := normalize(r.Prefix)
	if !isRepository(prefix) {
		return werror.Errorf("%q: prefix must be a registry path that ends with /, or one full repository", r.Prefix)
	}
	r.Prefix = prefix
	methods := 0
	for _, isSet := range []bool{r.Identity != "", r.IdentityRegexp != "", r.Key != "", r.Signed != nil} {
		if isSet {
			methods++
		}
	}
	if methods != 1 || (r.Signed != nil && *r.Signed) {
		return werror.Errorf("%s: set exactly one of identity, identityRegexp, key, or signed: false", prefix)
	}
	if (r.Identity != "" || r.IdentityRegexp != "") != (r.Issuer != "") {
		return werror.Errorf("%s: identity and identityRegexp need issuer, and other entries must not have it", prefix)
	}
	if err := r.prepareSigner(); err != nil {
		return werror.Wrap(err, "%s", prefix)
	}
	if r.Signatures != "" {
		signatures := normalize(r.Signatures)
		if r.Unsigned() || !isRepository(signatures) || strings.HasSuffix(signatures, "/") {
			return werror.Errorf("%s: signatures must be the full repository that holds the signatures", prefix)
		}
		r.Signatures = signatures
	}
	r.expects = expectation{
		identity: r.Identity, identityRegexp: r.IdentityRegexp, issuer: r.Issuer, signatures: r.Signatures, hash: r.hash,
	}
	if r.key != nil {
		r.expects.key = Fingerprint(r.key)
	}
	return nil
}

// prepareSigner parses the pattern, the key and the digest algorithm. The pattern must match a whole identity.
func (r *Rule) prepareSigner() error {
	if r.IdentityRegexp != "" {
		if _, err := regexp.Compile(r.IdentityRegexp); err != nil {
			return werror.Wrap(err, "identityRegexp is not valid")
		}
		pattern, err := regexp.Compile(`^(?:` + r.IdentityRegexp + `)$`)
		if err != nil {
			return werror.Wrap(err, "identityRegexp is not valid")
		}
		r.pattern = pattern
	}
	if r.Key == "" {
		if r.DigestAlgorithm != "" {
			return werror.Errorf("only an entry with a key can have digestAlgorithm")
		}
		return nil
	}
	key, err := cryptoutils.UnmarshalPEMToPublicKey([]byte(r.Key))
	if err != nil {
		return werror.Wrap(err, "key is not a public key in PEM format")
	}
	switch key.(type) {
	case *ecdsa.PublicKey, *rsa.PublicKey, ed25519.PublicKey:
	default:
		return werror.Errorf("key must be an ECDSA, RSA or Ed25519 key")
	}
	switch r.DigestAlgorithm {
	case "", "sha256":
		r.hash = crypto.SHA256
	case "sha384":
		r.hash = crypto.SHA384
	case "sha512":
		r.hash = crypto.SHA512
	default:
		return werror.Errorf("digestAlgorithm must be sha256, sha384 or sha512")
	}
	r.key = key
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// Fingerprint returns the SHA-256 fingerprint of a public key that Read accepts.
func Fingerprint(key crypto.PublicKey) string {
	der, err := cryptoutils.MarshalPublicKeyToDER(key)
	if err != nil {
		return ""
	}
	return FingerprintOf(sha256.Sum256(der))
}

// FingerprintOf returns the fingerprint of the public key with sum, the SHA-256 digest of its DER form.
func FingerprintOf(sum [sha256.Size]byte) string {
	return FingerprintPrefix + base64.RawStdEncoding.EncodeToString(sum[:])
}

// conflict returns the error for two rules that expect different signers for the image repository.
func conflict(repository string, first, second *Rule, remedy string) error {
	return werror.New(
		fmt.Sprintf("the signer lists differ for image %s: blueprint %q expects %s, and blueprint %q expects %s",
			repository, first.Blueprint, first, second.Blueprint, second), remedy, nil)
}

// indented returns the text of each error on its own indented lines. It goes in the message of an error,
// because the cli prints a cause only with --verbose.
func indented(failed []error) string {
	return "\n  " + strings.ReplaceAll(errors.Join(failed...).Error(), "\n", "\n  ")
}

// readFile returns the rules in file, or no rules when the file does not exist.
func readFile(file File) ([]*Rule, error) {
	data, err := os.ReadFile(file.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the list")
	}
	if !isOneDocument(string(data)) {
		return nil, werror.Errorf("the file must have one YAML document")
	}
	var content document
	decoder := yaml.NewDecoder(bytes.NewReader(data), yaml.DisallowUnknownField())
	if err := decoder.Decode(&content); err != nil && !errors.Is(err, io.EOF) {
		return nil, werror.Wrap(err, "failed to parse the list")
	}
	seen := make(map[string]bool)
	var failed []error
	for i, rule := range content.Signers {
		if rule == nil {
			failed = append(failed, werror.Errorf("the %s entry is empty", humanize.Ordinal(i+1)))
			continue
		}
		rule.Blueprint = file.Blueprint
		if err := rule.prepare(); err != nil {
			failed = append(failed, err)
		}
		if seen[rule.Prefix] {
			failed = append(failed, werror.Errorf("%s: duplicate prefix", rule.Prefix))
		}
		seen[rule.Prefix] = true
	}
	return slices.Clip(content.Signers), errors.Join(failed...)
}

// isOneDocument reports whether text has one YAML document at most. The YAML parser reads the first document only,
// and gives no error for the entries in the others.
func isOneDocument(text string) bool {
	started, ended := false, false
	for line := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		content := strings.TrimSpace(line)
		isMarker := strings.HasPrefix(line, "---")
		if !isMarker && (content == "" || content[0] == '#' || (!started && content[0] == '%')) {
			continue
		}
		if ended || (isMarker && started) {
			return false
		}
		started = true
		ended = strings.HasPrefix(line, "...")
	}
	return true
}

// isRepository reports whether path starts with a registry host and has a slash after it.
func isRepository(path string) bool {
	host, _, hasPath := strings.Cut(path, "/")
	return hasPath && repositoryPattern.MatchString(path) && (strings.ContainsAny(host, ".:") || host == "localhost")
}

// normalize returns the one form of a repository that has several names, so that no name avoids a rule.
// It writes the host in lower case with no default port and no final dot. Docker Hub gets one host and library/.
func normalize(repository string) string {
	host, path, hasPath := strings.Cut(repository, "/")
	if !hasPath {
		return repository
	}
	host, port, _ := strings.Cut(strings.ToLower(host), ":")
	host = strings.TrimRight(host, ".")
	if port != "" && port != "443" {
		host += ":" + port
	}
	switch host {
	case "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		host = dockerHub
	}
	if host == dockerHub && path != "" && !strings.Contains(path, "/") {
		path = "library/" + path
	}
	return host + "/" + path
}
