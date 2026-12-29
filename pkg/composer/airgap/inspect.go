package airgap

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/dustin/go-humanize"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
)

// The inspection checks a bundle that came to a site on a disk. It uses no network and writes nothing.
// It provides one report when the signature, every listed file and the list itself are correct, and an error
// that names the bad files otherwise. Every byte of the bundle is untrusted input.

// =============================================================================
// Constants
// =============================================================================

// maxSignatureSize and maxPublicKeySize are the largest files that the inspection reads to memory with the manifest.
const (
	maxSignatureSize = 64 << 10
	maxPublicKeySize = 16 << 10
)

// maxProblems is the number of bad files that an error names.
const maxProblems = 20

// notListed is the problem of a file that the manifest does not list.
const notListed = "is not in " + ManifestName

// maxPrintedLength is the number of characters of one text from the bundle that windsor prints.
const maxPrintedLength = 200

// maxValueLength is the number of characters of one text from the bundle in the report. A line of the report with
// the longest text fits in 80 columns. maxSources is the number of blueprints that the report names.
const (
	maxValueLength = 48
	maxSources     = 10
)

// =============================================================================
// Types
// =============================================================================

// InspectOptions sets what Inspect trusts. TrustedKey is a fingerprint that the user gives, and RecordedKey is the
// one that the context recorded. TrustedKey wins when both are set. AllowUnsigned accepts a bundle with no signature.
type InspectOptions struct {
	TrustedKey    string
	RecordedKey   string
	AllowUnsigned bool
}

// Report describes a bundle that passed the inspection. Key is empty when the bundle has no signature,
// and Trust is empty when nothing compared the key with a trusted key.
type Report struct {
	Manifest Manifest
	Digest   string
	Size     int64
	Files    int
	Key      string
	Trust    string
}

// topFiles holds the content of the files that prove the source of a bundle.
// The key is nil when the bundle has no signature.
type topFiles struct {
	manifest []byte
	size     int64
	names    []string
	key      *publicKey
}

// contextReader stops a long read when its context ends.
type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

// =============================================================================
// Public Methods
// =============================================================================

// Inspect checks the bundle in directory and returns its report. It checks the key and the signature first, then the
// size and the digest of each listed file, and then that the directory has nothing else.
// No option accepts a signature that is wrong or a file that is changed, missing or not listed.
func Inspect(ctx context.Context, directory string, options InspectOptions) (*Report, error) {
	if err := options.check(); err != nil {
		return nil, err
	}
	root, err := bundleRoot(directory)
	if err != nil {
		return nil, err
	}
	top, err := readTopFiles(root, options)
	if err != nil {
		return nil, err
	}
	report := &Report{Digest: digestOf(top.manifest), Size: top.size, Files: len(top.names)}
	if top.key != nil {
		report.Key = top.key.fingerprint()
		if report.Trust, err = options.trust(report.Key); err != nil {
			return nil, err
		}
	}
	manifest, err := parseBundleManifest(top.manifest)
	if err != nil {
		return nil, err
	}
	report.Manifest = *manifest
	if err := checkPaths(manifest.Files); err != nil {
		return nil, err
	}
	if err := checkContent(ctx, root, manifest.Files, top.names); err != nil {
		return nil, err
	}
	report.Files += len(manifest.Files)
	for _, file := range manifest.Files {
		report.Size += file.Size
	}
	return report, nil
}

// Read reads from the reader until the context ends.
func (r *contextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(data)
}

// String returns the key and how windsor trusted it, the digest, and then the contents of the bundle.
// The texts from the bundle come last, so that none of them can look like the lines about the key.
// The images that the builder did not verify are the last lines, each with the reason in the manifest.
func (r *Report) String() string {
	var text strings.Builder
	switch {
	case r.Key == "":
		text.WriteString("Signature   none. --allow-unsigned accepted this bundle, and nothing proves who built it.\n")
		text.WriteString("            Compare the digest with the digest that the builder of the bundle gives you.\n")
	case r.Trust == "":
		fmt.Fprintf(&text, "Key         %s\n", r.Key)
		text.WriteString("Trust       none. Windsor did not compare this key with a trusted key.\n")
		text.WriteString("            Compare the key with the trust sheet before you use this bundle.\n")
	default:
		fmt.Fprintf(&text, "Key         %s\n", r.Key)
		fmt.Fprintf(&text, "Trust       %s\n", r.Trust)
	}
	version := reportValue(r.Manifest.Versions["windsor"])
	if r.Manifest.Development {
		version += " (development build)"
	}
	fmt.Fprintf(&text, "Digest      %s\n", r.Digest)
	fmt.Fprintf(&text, "Size        %s\n", humanize.Bytes(uint64(max(r.Size, 0))))
	fmt.Fprintf(&text, "Files       %d, all correct\n", r.Files)
	fmt.Fprintf(&text, "Contents    %s\n", strings.Join(r.Manifest.counts(), ", "))
	fmt.Fprintf(&text, "Context     %s\n", reportValue(r.Manifest.Context))
	fmt.Fprintf(&text, "Windsor     %s\n", version)
	label, sources := "Sources", r.Manifest.sources()
	for _, source := range sources[:min(len(sources), maxSources)] {
		fmt.Fprintf(&text, "%-11s %s\n", label, reportValue(source))
		label = ""
	}
	if more := len(sources) - maxSources; more > 0 {
		fmt.Fprintf(&text, "            and %d more\n", more)
	}
	if counts := r.Manifest.signatures(); len(counts) > 0 {
		fmt.Fprintf(&text, "Images      %s\n", strings.Join(counts, ", "))
	}
	writeRows(&text, "Unverified", r.Manifest.unverified(maxPrintedLength))
	writeRows(&text, "No signer", r.Manifest.unlisted())
	return text.String()
}

// =============================================================================
// Private Methods
// =============================================================================

// check fails when the options do not go together or when a fingerprint is not valid.
func (o InspectOptions) check() error {
	if o.TrustedKey != "" && o.AllowUnsigned {
		return werror.New("--trust-key does not work with --allow-unsigned",
			"Remove --allow-unsigned to check the key, or remove --trust-key.", nil)
	}
	if o.RecordedKey != "" && o.AllowUnsigned {
		return werror.New(
			"--allow-unsigned does not work in this context, because the context recorded a key in "+TrustedKeyName,
			"Remove --allow-unsigned to check the bundle with that key. "+
				"To check a bundle with no signature, run the command in a directory outside of the project.",
			nil,
		)
	}
	for _, key := range []string{o.TrustedKey, o.RecordedKey} {
		if key == "" {
			continue
		}
		if err := checkFingerprint(key); err != nil {
			return err
		}
	}
	return nil
}

// trust returns how the options trust the key with fingerprint, or an empty text when they have no trusted key.
// It fails when the trusted key is a different key.
func (o InspectOptions) trust(fingerprint string) (string, error) {
	trusted, source := o.TrustedKey, "the key is the same as --trust-key"
	if trusted == "" {
		trusted, source = o.RecordedKey, "the key is the same as the key that the context recorded"
	}
	if trusted == "" {
		return "", nil
	}
	if trusted != fingerprint {
		return "", signatureError(
			fmt.Sprintf("the key in %s that signed %s is %s, but the trusted key is %s",
				PublicKeyName, ManifestName, fingerprint, trusted), nil)
	}
	return source, nil
}

// =============================================================================
// Helpers
// =============================================================================

// bundleRoot returns directory with no symlink in its path. It fails when directory is not a bundle.
func bundleRoot(directory string) (string, error) {
	root, err := filepath.EvalSymlinks(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return "", werror.New("there is no directory "+directory, "Give the directory of the bundle.", nil)
	}
	if err != nil {
		return "", werror.Wrap(err, "failed to find %s", directory)
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", werror.Wrap(err, "failed to read %s", directory)
	}
	if !info.IsDir() {
		return "", werror.New(directory+" is a file", "Unpack the archive, and give the directory.", nil)
	}
	if _, err := os.Lstat(filepath.Join(root, ManifestName)); errors.Is(err, fs.ErrNotExist) {
		return "", werror.New(directory+" is not a complete air-gapped bundle, because it has no "+ManifestName,
			"Give the directory that windsor bundle --air-gap wrote.", nil)
	}
	return root, nil
}

// readTopFiles returns the manifest, and the key when its signature is correct. It reads each file one time, so
// the caller parses the same bytes that the signature covers. A signature that is there must be correct.
func readTopFiles(root string, options InspectOptions) (*topFiles, error) {
	manifest, err := readTopFile(root, ManifestName, maxManifestSize)
	if err != nil {
		return nil, err
	}
	top := &topFiles{manifest: manifest, size: int64(len(manifest)), names: []string{ManifestName}}
	if _, err := os.Lstat(filepath.Join(root, SignatureName)); errors.Is(err, fs.ErrNotExist) {
		if options.AllowUnsigned {
			return top, nil
		}
		remedy := "Get a signed bundle. To accept this bundle one time with no proof of its source, add --allow-unsigned."
		if options.TrustedKey != "" || options.RecordedKey != "" {
			remedy = "Get a bundle that the trusted key signed."
		}
		return nil, werror.New("the bundle has no signature, because "+SignatureName+" is missing", remedy, nil)
	}
	signed, err := readTopFile(root, SignatureName, maxSignatureSize)
	if err != nil {
		return nil, err
	}
	encoded, err := readTopFile(root, PublicKeyName, maxPublicKeySize)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, signatureError("the bundle has a signature, but "+PublicKeyName+" is missing", nil)
	}
	if err != nil {
		return nil, err
	}
	if top.key, err = parsePublicKey(encoded); err != nil {
		return nil, err
	}
	if err := top.key.checkSignature(signed, manifest); err != nil {
		return nil, err
	}
	top.names = append(top.names, SignatureName, PublicKeyName)
	top.size += int64(len(signed) + len(encoded))
	return top, nil
}

// readTopFile returns the content of a file at the top of the bundle. The file must be a regular file of limit
// bytes at most.
func readTopFile(root, name string, limit int64) ([]byte, error) {
	in, err := openRegular(filepath.Join(root, name))
	if err != nil {
		return nil, werror.Wrap(err, "failed to read %s", name)
	}
	defer in.Close()
	data, tooLarge, err := readAtMost(in, limit)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read %s", name)
	}
	if tooLarge {
		return nil, signatureError(name+" is too large", nil)
	}
	return data, nil
}

// openRegular opens the file at name, and fails when it is a symlink or a special file.
func openRegular(name string) (*os.File, error) {
	before, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, signatureError(filepath.Base(name)+" is "+describeMode(before.Mode()), nil)
	}
	in, err := os.Open(name) // #nosec G304 -- a path in the bundle that is a regular file
	if err != nil {
		return nil, err
	}
	after, err := in.Stat()
	if err == nil && !os.SameFile(before, after) {
		err = werror.Errorf("the file changed during the check")
	}
	if err != nil {
		return nil, errors.Join(err, in.Close())
	}
	return in, nil
}

// checkPaths fails when a path in files can point outside of the bundle, or when two paths are the same on
// a file system that ignores case. It uses the same rules on each operating system.
func checkPaths(files []File) error {
	seen := make(map[string]string, len(files)+1)
	for _, name := range []string{ManifestName, SignatureName, PublicKeyName} {
		seen[foldPath(name)] = name
	}
	for _, file := range files {
		if !fs.ValidPath(file.Path) || file.Path == "." || !filepath.IsLocal(filepath.FromSlash(file.Path)) ||
			strings.ContainsAny(file.Path, `\:`) || strings.ContainsFunc(file.Path, unicode.IsControl) {
			return signatureError(ManifestName+" lists the path "+printable(file.Path)+", which is not valid", nil)
		}
		if other, ok := seen[foldPath(file.Path)]; ok {
			return signatureError(fmt.Sprintf("%s lists %s, but that is the same file as %s on some disks",
				ManifestName, printable(file.Path), printable(other)), nil)
		}
		seen[foldPath(file.Path)] = file.Path
	}
	return nil
}

// checkContent fails when a listed file is missing or has another size or digest, or when the bundle has a file that
// neither files nor top names. It checks every file, and names the bad ones in the order of their paths.
func checkContent(ctx context.Context, root string, files []File, top []string) error {
	found, problems, err := listBundle(ctx, root)
	if err != nil {
		return err
	}
	for _, name := range top {
		delete(found, name)
	}
	for i, file := range files {
		info, ok := found[file.Path]
		delete(found, file.Path)
		if !ok {
			if _, known := problems[file.Path]; !known {
				problems[file.Path] = "is missing"
			}
			continue
		}
		problem, err := checkFile(ctx, root, file, info)
		if err != nil {
			return err
		}
		if problem != "" {
			problems[file.Path] = problem
		}
		presenter.Progress(ctx, fmt.Sprintf("%d/%d", i+1, len(files)))
	}
	for name := range found {
		problems[name] = notListed
	}
	return problemsError(root, problems)
}

// listBundle returns each regular file under root by slash-separated path, and a problem for each other thing that
// is not a directory. It does not follow a symlink.
func listBundle(ctx context.Context, root string) (map[string]fs.FileInfo, map[string]string, error) {
	found, problems := make(map[string]fs.FileInfo), make(map[string]string)
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if walkErr != nil {
			problems[relative] = "cannot be read"
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		switch {
		case err != nil:
			problems[relative] = "cannot be read"
		case !info.Mode().IsRegular():
			problems[relative] = "is " + describeMode(info.Mode())
		default:
			found[relative] = info
		}
		return nil
	})
	return found, problems, werror.Wrap(err, "failed to read the bundle")
}

// checkFile returns what is wrong with the file that the manifest lists as file, or an empty text.
// It compares the size first, and it never reads more than the listed size and one byte.
func checkFile(ctx context.Context, root string, file File, info fs.FileInfo) (string, error) {
	if info.Size() != file.Size {
		return fmt.Sprintf("has %d bytes instead of %d", info.Size(), file.Size), nil
	}
	in, err := openRegular(filepath.Join(root, filepath.FromSlash(file.Path)))
	if err != nil {
		return "cannot be read", nil
	}
	defer in.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(&contextReader{ctx: ctx, reader: in}, file.Size+1))
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "cannot be read", nil
	}
	if size != file.Size || "sha256:"+hex.EncodeToString(hash.Sum(nil)) != file.Digest {
		return "is changed", nil
	}
	return "", nil
}

// problemsError returns the error for the problems by path of the bundle at root, or nil when there are none.
// It names maxProblems files.
func problemsError(root string, problems map[string]string) error {
	if len(problems) == 0 {
		return nil
	}
	names := make([]string, 0, len(problems))
	for name := range problems {
		names = append(names, name)
	}
	slices.Sort(names)
	lines := make([]string, 0, maxProblems+1)
	for _, name := range names[:min(len(names), maxProblems)] {
		lines = append(lines, printable(name)+" "+problems[name])
	}
	if more := len(names) - maxProblems; more > 0 {
		lines = append(lines, "and "+strconv.Itoa(more)+" more")
	}
	message := "the bundle is not the one that " + ManifestName + " describes:\n  " + strings.Join(lines, "\n  ")
	remedy := cmp.Or(
		macOSRemedy(root, problems),
		"Do not use this bundle. Copy it again from its source, or get a new copy.",
	)
	return werror.New(message, remedy, nil)
}

// macOSRemedy returns how to remove the files that macOS adds to the bundle at root, or an empty text when problems
// has anything else. macOS adds a ._ file for each file with extended attributes on a disk such as exFAT, and
// Finder adds .DS_Store files. dot_clean removes only the ._ files.
func macOSRemedy(root string, problems map[string]string) string {
	attributes, finder := false, false
	for name, problem := range problems {
		base := path.Base(name)
		switch {
		case problem != notListed:
			return ""
		case base == ".DS_Store":
			finder = true
		case strings.HasPrefix(base, "._"):
			attributes = true
		default:
			return ""
		}
	}
	command := "dot_clean -m '" + strings.ReplaceAll(root, "'", `'\''`) + "'"
	switch {
	case attributes && finder:
		return "macOS added these files. Run " + command + " and delete each .DS_Store file, then check the bundle again."
	case attributes:
		return "macOS adds these files on a disk such as exFAT. Run " + command + ", then check the bundle again."
	default:
		return "macOS added these files. Delete each .DS_Store file, then check the bundle again."
	}
}

// describeMode returns a name for mode, the mode of something that is not a regular file.
func describeMode(mode fs.FileMode) string {
	switch {
	case mode&fs.ModeSymlink != 0:
		return "a symlink"
	case mode.IsDir():
		return "a directory"
	}
	return "a special file"
}

// foldPath returns the form of name that two names share when a file system can treat them as one.
func foldPath(name string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(path.Clean(name))))
}

// printable returns text from a bundle in a form that cannot control a terminal. It cuts a long text. It quotes
// a text with a run of spaces, because the terminal can wrap that text into a line that looks like another line.
func printable(text string) string {
	return printableUpTo(text, maxPrintedLength)
}

// printableUpTo does the same as printable, with a limit in characters.
func printableUpTo(text string, limit int) string {
	text = shortened(text, limit)
	if text == "" || strings.Contains(text, "  ") || strings.TrimSpace(text) != text ||
		strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) || r == unicode.ReplacementChar }) {
		return strconv.QuoteToASCII(text)
	}
	return text
}

// reportValue returns text from a bundle as one short value of the report. It joins the words with one space.
// It quotes a text that had other spaces, and a text with a character that is not ASCII.
func reportValue(text string) string {
	text = shortened(text, maxPrintedLength)
	joined := strings.Join(strings.Fields(text), " ")
	quoted := strconv.QuoteToASCII(joined)
	if joined != "" && joined == text && quoted == `"`+joined+`"` {
		return shortened(joined, maxValueLength-len("..."))
	}
	return shortened(quoted, maxValueLength-len("..."))
}

// safeCause returns err with each text in a form that cannot control a terminal. An error of a parser can repeat
// a text of the bundle. The protobuf parser writes a no-break space in some builds, and windsor prints a space.
func safeCause(err error) error {
	return safeCauseUpTo(err, maxPrintedLength)
}

// safeCauseUpTo does the same as safeCause, with a limit in characters for each text.
func safeCauseUpTo(err error, limit int) error {
	return werror.MapText(err, func(text string) string {
		if text == "" {
			return ""
		}
		return printableUpTo(strings.ReplaceAll(text, "\u00a0", " "), limit)
	})
}

// shortened returns the first limit characters of text, and three dots when text is longer.
func shortened(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}
