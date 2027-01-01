// The digest scanner finds the image references with a digest in a blueprint source tree.
// It provides one DigestReference for each @sha256 digest that is outside a comment.
// It reads the same files as the artifact tag scan, and no blueprint test files.
// A bare sha256 value and a URL give no reference, but a docker:// image URL does, without its scheme.

package artifact

import (
	"io/fs"
	"regexp"
	"strings"
)

// =============================================================================
// Constants
// =============================================================================

// heredocPattern matches the start of a Terraform heredoc, and captures its end word.
var heredocPattern = regexp.MustCompile(`<<-?([A-Za-z_]\w*)\s*$`)

// noArtifactPattern matches the comment that says no cluster pulls the image on its line. It has no
// key=value pair, so the artifact tag scan does not read it.
var noArtifactPattern = regexp.MustCompile(`(?:#|//)\s*artifact:\s+none(?:\s|$)`)

// digestReferencePattern matches an image reference or a value that ends with an @sha256 digest.
var digestReferencePattern = regexp.MustCompile(`([^\s"'=,\[\]<>|]*)@(sha256:[0-9a-fA-F]{64})(?:[^0-9a-fA-F]|$)`)

// testFileSuffixes are the names of blueprint test files. Composition does not read them.
var testFileSuffixes = []string{".test.yaml", ".test.yml"}

// =============================================================================
// Types
// =============================================================================

// DigestReference is one value with an @sha256 digest. Value is the text that holds the digest, such as
// repo:tag@sha256:<hex>, or the tag value of a Helm chart. File is relative to the source root.
type DigestReference struct {
	Value  string
	Digest string
	File   string
	Line   int
}

// =============================================================================
// Public Methods
// =============================================================================

// ScanDigests returns the digest references in the content of one file, in line order.
// It does not read the text of a # comment, or of a // or /* */ comment in a Terraform file.
// A Terraform heredoc holds text, such as a script, so only a # comment applies in it.
// A line that an "artifact: none" comment binds to gives no reference.
func ScanDigests(filePath string, content []byte) []DigestReference {
	terraformFile := strings.HasSuffix(filePath, ".tf") || strings.HasSuffix(filePath, ".tfvars")
	var refs []DigestReference
	inBlock := false
	heredocEnd := ""
	lines := strings.Split(string(content), "\n")
	unpulled := unpulledLines(lines)
	for i, line := range lines {
		var code string
		switch {
		case heredocEnd != "":
			if strings.TrimSpace(line) == heredocEnd {
				heredocEnd = ""
			}
			code = codeOf(line, false, &inBlock)
		default:
			code = codeOf(line, terraformFile, &inBlock)
			if terraformFile {
				if m := heredocPattern.FindStringSubmatch(strings.TrimRight(code, "\r")); m != nil {
					heredocEnd = m[1]
				}
			}
		}
		if unpulled[i+1] {
			continue
		}
		for _, m := range digestReferencePattern.FindAllStringSubmatch(code, -1) {
			image := strings.TrimPrefix(m[1], "docker://")
			if strings.Contains(image, "://") {
				continue
			}
			refs = append(refs, DigestReference{
				Value:  image + "@" + m[2],
				Digest: strings.ToLower(m[2]),
				File:   filePath,
				Line:   i + 1,
			})
		}
	}
	return refs
}

// ScanDigestsDir returns the digest references in the files that ScanTagsDir reads.
func ScanDigestsDir(root string) ([]DigestReference, error) {
	var refs []DigestReference
	err := walkTagFiles(root, func(path string, content []byte) error {
		if !isTestFile(path) {
			refs = append(refs, ScanDigests(path, content)...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return refs, nil
}

// ScanDigestsScoped returns the digest references in the files that ScanTagsScoped reads for scope.
// It returns no notes, because ScanTagsScoped gives the notes for the same scope.
func ScanDigestsScoped(root string, scope TagScope) ([]DigestReference, error) {
	scan, err := newScopedScan(root, scope)
	if err != nil {
		return nil, err
	}
	var refs []DigestReference
	for _, file := range scan.sortedFiles() {
		if isTestFile(file) {
			continue
		}
		content, err := fs.ReadFile(scan.fsys, file)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ScanDigests(file, content)...)
	}
	return refs, nil
}

// =============================================================================
// Helpers
// =============================================================================

// unpulledLines returns the 1-based numbers of the lines that an "artifact: none" comment binds to.
// It binds as an artifact tag does: to its own line after code, and to the next code line otherwise.
func unpulledLines(lines []string) map[int]bool {
	unpulled := make(map[int]bool)
	for i, line := range lines {
		loc := noArtifactPattern.FindStringIndex(line)
		if loc == nil {
			continue
		}
		code := strings.TrimSpace(line[:loc[0]])
		if code != "" && !strings.HasPrefix(code, "#") && !strings.HasPrefix(code, "//") {
			unpulled[i+1] = true
		} else if _, next := nextValueLine(lines, i+1); next > 0 {
			unpulled[next] = true
		}
	}
	return unpulled
}

// isTestFile reports whether the file at path is a blueprint test file.
func isTestFile(path string) bool {
	for _, suffix := range testFileSuffixes {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

// codeOf returns line without its comment text. inBlock holds the state of a /* */ comment between lines.
// A marker inside quotes is not a comment. In a Terraform file, only a double quote opens a string.
// In another file, a # counts only at the start of the line or after a space, and a quote opens only
// where a value can start, so an apostrophe in a word opens no quote.
func codeOf(line string, terraformFile bool, inBlock *bool) string {
	var code strings.Builder
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		rest := line[i:]
		atStart := i == 0 || strings.IndexByte(" \t[{(=,:", line[i-1]) >= 0
		afterSpace := i == 0 || line[i-1] == ' ' || line[i-1] == '\t'
		switch {
		case *inBlock:
			if strings.HasPrefix(rest, "*/") {
				*inBlock = false
				i++
			}
			continue
		case quote != 0:
			if c == '\\' && quote == '"' && i+1 < len(line) {
				code.WriteByte(c)
				i++
				c = line[i]
			} else if c == '\'' && quote == '\'' && i+1 < len(line) && line[i+1] == '\'' {
				code.WriteByte(c)
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' && (terraformFile || atStart), c == '\'' && !terraformFile && atStart:
			quote = c
		case c == '#' && (terraformFile || afterSpace):
			return code.String()
		case terraformFile && strings.HasPrefix(rest, "//"):
			return code.String()
		case terraformFile && strings.HasPrefix(rest, "/*"):
			*inBlock = true
			i++
			continue
		}
		code.WriteByte(c)
	}
	return code.String()
}
