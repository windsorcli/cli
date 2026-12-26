// The BlueprintWriter is the writer of the user blueprint file.
// It provides Write, which writes contexts/<context>/blueprint.yaml.
// The file holds metadata and sources, and selects components from the sources.
// Write keeps an existing file unless the caller asks to overwrite it.
// UpdateSourceURLs changes the source URLs of an existing file and keeps everything else.

package blueprint

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime"
)

// =============================================================================
// Types
// =============================================================================

// BaseBlueprintWriter provides the default implementation of the BlueprintWriter interface.
type BaseBlueprintWriter struct {
	runtime *runtime.Runtime
	shims   *Shims
}

// =============================================================================
// Interfaces
// =============================================================================

// BlueprintWriter writes the final composed blueprint to contexts/<context>/blueprint.yaml.
type BlueprintWriter interface {
	Write(blueprint *blueprintv1alpha1.Blueprint, overwrite bool, initBlueprintURLs ...string) error
	UpdateSourceURLs(urls map[string]string) error
}

// lineEdit is one change to a line of blueprint.yaml. The edit removes the line, keeps only its
// comment, or adds a line after it.
type lineEdit struct {
	remove bool
	insert string
}

// lineSpan replaces the runes from from up to to in a line of blueprint.yaml with text.
type lineSpan struct {
	from int
	to   int
	text string
}

// =============================================================================
// Constructor
// =============================================================================

// NewBlueprintWriter creates a new BlueprintWriter that persists blueprints to the filesystem.
// The runtime provides the config root path where blueprint.yaml will be written. Optional
// overrides allow replacing the shims for testing file system operations.
func NewBlueprintWriter(rt *runtime.Runtime) *BaseBlueprintWriter {
	if rt == nil {
		panic("runtime is required")
	}

	return &BaseBlueprintWriter{
		runtime: rt,
		shims:   NewShims(),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Write saves the blueprint to blueprint.yaml in the config root, in its referential form: metadata,
// repository, and sources, with no components. Components come from the sources; "windsor show
// blueprint" shows the full blueprint. When overwrite is false and the file exists, Write does
// nothing. initBlueprintURLs become sources, and only oci:// sources get install: true.
func (w *BaseBlueprintWriter) Write(blueprint *blueprintv1alpha1.Blueprint, overwrite bool, initBlueprintURLs ...string) error {
	if blueprint == nil {
		return fmt.Errorf("cannot write nil blueprint")
	}

	configRoot := w.runtime.ConfigRoot
	if configRoot == "" {
		return fmt.Errorf("config root is empty")
	}

	yamlPath := filepath.Join(configRoot, "blueprint.yaml")

	fileExists := true
	if _, err := w.shims.Stat(yamlPath); os.IsNotExist(err) {
		fileExists = false
	} else if err != nil {
		return werror.Wrap(err, "error checking file existence")
	}

	if !overwrite && fileExists {
		return nil
	}

	if err := w.shims.MkdirAll(filepath.Dir(yamlPath), 0755); err != nil {
		return werror.Wrap(err, "error creating directory")
	}

	referential := w.createMinimalBlueprint(blueprint, initBlueprintURLs...)
	data, err := w.shims.YamlMarshal(referential)
	if err != nil {
		return werror.Wrap(err, "error marshalling blueprint")
	}

	header := []byte(`# This file selects and overrides components from underlying blueprint sources.
# To see the fully rendered blueprint, run: windsor show blueprint
`)
	data = append(header, data...)

	if err := w.shims.WriteFile(yamlPath, data, 0644); err != nil {
		return werror.Wrap(err, "error writing blueprint.yaml")
	}

	return nil
}

// UpdateSourceURLs sets a new url on the named sources of blueprint.yaml and removes their ref.
// The keys of urls are source names. UpdateSourceURLs edits the bytes of the file, so comments,
// key order, and every other field stay. It adds no source. It returns an error and leaves the file
// unchanged when the file does not list a name, or when it cannot make the edit without a change to
// another field.
func (w *BaseBlueprintWriter) UpdateSourceURLs(urls map[string]string) error {
	path := filepath.Join(w.runtime.ConfigRoot, "blueprint.yaml")
	data, err := w.shims.ReadFile(path)
	if err != nil {
		return werror.Wrap(err, "error reading blueprint.yaml")
	}
	updated, err := w.editSourceURLs(data, urls)
	if err != nil {
		return werror.New(fmt.Sprintf("Windsor cannot update blueprint.yaml: %v.", err),
			"Set the new source URLs in blueprint.yaml, then run the command again.", nil)
	}
	if err := w.shims.WriteFile(path, updated, 0644); err != nil {
		return werror.Wrap(err, "error writing blueprint.yaml")
	}
	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// createMinimalBlueprint builds the referential form: metadata, repository, and sources. It leaves
// out Backend, because the composer takes the backend from the facets on every run.
// initBlueprintURLs become install sources, named by the metadata of their loaded blueprints.
// When contexts/_template exists, it adds a "template" source with install: true and no URL.
// It drops the CRDs of each source, because the composer derives them from the source's facets.
func (w *BaseBlueprintWriter) createMinimalBlueprint(blueprint *blueprintv1alpha1.Blueprint, initBlueprintURLs ...string) *blueprintv1alpha1.Blueprint {
	metadata := blueprint.Metadata
	if w.runtime != nil && w.runtime.ContextName != "" {
		metadata.Name = w.runtime.ContextName
		metadata.Description = fmt.Sprintf("Blueprint for the %s context", w.runtime.ContextName)
	}

	minimal := &blueprintv1alpha1.Blueprint{
		Kind:       blueprint.Kind,
		ApiVersion: blueprint.ApiVersion,
		Metadata:   metadata,
		Sources:    make([]blueprintv1alpha1.Source, 0),
	}
	if blueprint.Repository.Url != "" {
		minimal.Repository = blueprint.Repository
	}

	trueVal := true
	existingSourceNames := make(map[string]bool)
	hasTemplateSource := false
	localTemplateExists := false
	if w.runtime != nil && w.runtime.TemplateRoot != "" {
		if _, err := w.shims.Stat(w.runtime.TemplateRoot); err == nil {
			localTemplateExists = true
		}
	}

	for _, source := range blueprint.Sources {
		if source.Name == "template" {
			if !localTemplateExists {
				continue
			}
			hasTemplateSource = true
			templateSource := blueprintv1alpha1.Source{
				Name:    "template",
				Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false},
			}
			minimal.Sources = append(minimal.Sources, templateSource)
			existingSourceNames[source.Name] = true
			continue
		}
		existingSourceNames[source.Name] = true
		cleanedSource := source
		cleanedSource.Crds = nil
		if cleanedSource.Install != nil && !cleanedSource.Install.IsExpr {
			if cleanedSource.Install.Value != nil && !*cleanedSource.Install.Value {
				cleanedSource.Install = nil
			}
		}
		minimal.Sources = append(minimal.Sources, cleanedSource)
	}

	for _, url := range initBlueprintURLs {
		if url == "" {
			continue
		}
		if localTemplateExists && url == constants.GetEffectiveBlueprintURL() {
			continue
		}
		source := w.findSourceByURL(blueprint, url)
		if source != nil && (source.Name == "template" && source.Url != "") {
			source = nil
		}
		if source != nil && !existingSourceNames[source.Name] {
			sourceCopy := *source
			sourceCopy.Crds = nil
			if strings.HasPrefix(sourceCopy.Url, "oci://") {
				sourceCopy.Install = &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}
			}
			minimal.Sources = append(minimal.Sources, sourceCopy)
			existingSourceNames[source.Name] = true
		} else if source == nil {
			sourceName := w.getSourceNameFromURL(url)
			if !existingSourceNames[sourceName] {
				newSource := blueprintv1alpha1.Source{
					Name: sourceName,
					Url:  url,
				}
				if strings.HasPrefix(url, "oci://") {
					newSource.Install = &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}
				}
				minimal.Sources = append(minimal.Sources, newSource)
				existingSourceNames[sourceName] = true
			}
		}
	}

	explicitBlueprint := false
	for _, u := range initBlueprintURLs {
		if u != "" && u != constants.GetEffectiveBlueprintURL() {
			explicitBlueprint = true
			break
		}
	}
	if !hasTemplateSource && localTemplateExists && !explicitBlueprint {
		templateSource := blueprintv1alpha1.Source{
			Name:    "template",
			Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false},
		}
		minimal.Sources = append(minimal.Sources, templateSource)
	}

	return minimal
}

// findSourceByURL finds a source in the composed blueprint that matches the given URL.
// This is used to get the correct source name from the blueprint's metadata rather than
// deriving it from the URL. Returns nil if no matching source is found.
func (w *BaseBlueprintWriter) findSourceByURL(blueprint *blueprintv1alpha1.Blueprint, url string) *blueprintv1alpha1.Source {
	if blueprint == nil {
		return nil
	}
	normalizedURL := w.normalizeURL(url)
	for i := range blueprint.Sources {
		sourceURL := blueprint.Sources[i].Url
		if blueprint.Sources[i].Ref.Tag != "" {
			sourceURL = fmt.Sprintf("%s:%s", sourceURL, blueprint.Sources[i].Ref.Tag)
		}
		if w.normalizeURL(sourceURL) == normalizedURL {
			return &blueprint.Sources[i]
		}
	}
	return nil
}

// normalizeURL normalizes a URL for comparison by ensuring it has the oci:// prefix
// and handles tag variations.
func (w *BaseBlueprintWriter) normalizeURL(url string) string {
	normalized := strings.TrimPrefix(url, "oci://")
	if !strings.HasPrefix(url, "oci://") {
		normalized = "oci://" + normalized
	}
	return normalized
}

// getSourceNameFromURL extracts a source name from a blueprint URL. For OCI URLs, it uses the
// repository name via artifact.ParseOCIReference. This is a fallback when the source cannot be
// found in the composed blueprint. Returns "blueprint" when parsing fails or URL is not OCI.
func (w *BaseBlueprintWriter) getSourceNameFromURL(url string) string {
	info, _ := artifact.ParseOCIReference(url)
	if info != nil {
		return info.Name
	}
	return "blueprint"
}

// editSourceURLs returns data with the new url on each named source and without its ref. It
// parses the result and compares it with the expected blueprint, and returns an error on any
// other difference.
func (w *BaseBlueprintWriter) editSourceURLs(data []byte, urls map[string]string) ([]byte, error) {
	text, bom := strings.CutPrefix(string(data), "\ufeff")
	crlf := strings.Count(text, "\n") > 0 && strings.Count(text, "\r\n") == strings.Count(text, "\n")
	if crlf {
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	source := []byte(text)

	file, err := parser.ParseBytes(source, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	if len(file.Docs) == 0 {
		return nil, fmt.Errorf("the file is empty")
	}

	var items []ast.Node
	for _, doc := range file.Docs {
		for _, entry := range mappingEntries(doc.Body) {
			if entry.Key.GetToken().Value == "sources" {
				if sequence, ok := entry.Value.(*ast.SequenceNode); ok {
					items = sequence.Values
				}
			}
		}
	}

	lines := strings.SplitAfter(text, "\n")
	spans := map[int][]lineSpan{}
	edits := map[int]lineEdit{}
	found := map[string]bool{}
	for _, item := range items {
		entries := map[string]*ast.MappingValueNode{}
		for _, entry := range mappingEntries(item) {
			entries[entry.Key.GetToken().Value] = entry
		}
		nameEntry, ok := entries["name"]
		if !ok {
			continue
		}
		name := nameEntry.Value.GetToken().Value
		url, moving := urls[name]
		if !moving {
			continue
		}
		if found[name] {
			return nil, fmt.Errorf("two sources have the name %q", name)
		}
		found[name] = true

		mapping, _ := item.(*ast.MappingNode)
		flow := mapping != nil && mapping.IsFlowStyle
		if urlEntry, ok := entries["url"]; ok {
			if err := replaceScalar(lines, spans, urlEntry.Value, url); err != nil {
				return nil, fmt.Errorf("source %q: %w", name, err)
			}
		} else {
			position := nameEntry.Key.GetToken().Position
			if flow {
				return nil, fmt.Errorf("source %q has no url", name)
			}
			edits[position.Line-1] = lineEdit{insert: strings.Repeat(" ", position.Column-1) + "url: " + url}
		}
		if refEntry, ok := entries["ref"]; ok {
			if err := removeRef(lines, spans, edits, refEntry, flow); err != nil {
				return nil, fmt.Errorf("source %q: %w", name, err)
			}
		}
	}
	for name := range urls {
		if !found[name] {
			return nil, fmt.Errorf("it does not list the source %q", name)
		}
	}

	applyLineSpans(lines, spans)
	updated := applyLineEdits(lines, edits)
	if err := w.checkOnlySourcesChanged(source, []byte(updated), urls); err != nil {
		return nil, err
	}
	if crlf {
		updated = strings.ReplaceAll(updated, "\n", "\r\n")
	}
	if bom {
		updated = "\ufeff" + updated
	}
	return []byte(updated), nil
}

// checkOnlySourcesChanged parses both files. It returns an error unless the only differences are
// the url and ref of the sources in urls.
func (w *BaseBlueprintWriter) checkOnlySourcesChanged(before, after []byte, urls map[string]string) error {
	var want, got blueprintv1alpha1.Blueprint
	if err := w.shims.YamlUnmarshal(before, &want); err != nil {
		return err
	}
	if len(want.Sources) == 0 {
		return fmt.Errorf("the edit cannot be checked")
	}
	for i := range want.Sources {
		if url, ok := urls[want.Sources[i].Name]; ok {
			want.Sources[i].Url = url
			want.Sources[i].Ref = blueprintv1alpha1.Reference{}
		}
	}
	if err := w.shims.YamlUnmarshal(after, &got); err != nil {
		return fmt.Errorf("the edit does not parse: %w", err)
	}
	if !reflect.DeepEqual(want, got) {
		return fmt.Errorf("the edit changes other fields")
	}
	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// mappingEntries returns the key and value pairs of a mapping node, or nil for another node.
func mappingEntries(node ast.Node) []*ast.MappingValueNode {
	switch n := node.(type) {
	case *ast.MappingNode:
		return n.Values
	case *ast.MappingValueNode:
		return []*ast.MappingValueNode{n}
	}
	return nil
}

// replaceScalar adds a span that writes value over the string scalar node and keeps its quote
// style.
func replaceScalar(lines []string, spans map[int][]lineSpan, node ast.Node, value string) error {
	scalar, ok := node.(*ast.StringNode)
	if !ok {
		return fmt.Errorf("the url is not a plain string")
	}
	position := scalar.GetToken().Position
	line := []rune(lines[position.Line-1])
	start := position.Column - 1
	if start >= len(line) {
		return fmt.Errorf("the url position is not valid")
	}
	end := start + len([]rune(scalar.Value))
	if quote := line[start]; quote == '"' || quote == '\'' {
		start++
		end = start + len([]rune(scalar.Value))
		if end >= len(line) || line[end] != quote {
			return fmt.Errorf("the quoted url has escapes")
		}
	}
	if end > len(line) || string(line[start:end]) != scalar.Value {
		return fmt.Errorf("the url is not on one line")
	}
	spans[position.Line-1] = append(spans[position.Line-1], lineSpan{from: start, to: end, text: value})
	return nil
}

// removeRef removes the ref of a source. A block entry loses the ref key and the deeper lines
// below it. A flow entry, or an entry that starts with ref, gets an empty ref, because the line
// also holds the syntax of the source.
func removeRef(lines []string, spans map[int][]lineSpan, edits map[int]lineEdit, ref *ast.MappingValueNode, flow bool) error {
	position := ref.Key.GetToken().Position
	index := position.Line - 1
	column := position.Column - 1
	line := []rune(lines[index])
	startsItem := strings.TrimSpace(string(line[:column])) != ""

	if flow {
		value := []rune(lines[index])
		open := strings.IndexRune(string(value[column:]), '{')
		if open < 0 {
			return fmt.Errorf("the ref is not on one line")
		}
		from := column + len([]rune(string(value[column:])[:open]))
		to := from
		for to < len(value) && value[to] != '}' {
			to++
		}
		if to == len(value) {
			return fmt.Errorf("the ref is not on one line")
		}
		spans[index] = append(spans[index], lineSpan{from: from, to: to + 1, text: "{}"})
		return nil
	}

	for next := index + 1; next < len(lines); next++ {
		text := strings.TrimRight(lines[next], "\r\n")
		trimmed := strings.TrimLeft(text, " ")
		if trimmed == "" {
			continue
		}
		if len(text)-len(trimmed) <= column {
			break
		}
		if !strings.HasPrefix(trimmed, "#") {
			edits[next] = lineEdit{remove: true}
		}
	}
	if startsItem {
		end := len([]rune(strings.TrimRight(lines[index], "\r\n")))
		spans[index] = append(spans[index], lineSpan{from: column, to: end, text: "ref: {}"})
		return nil
	}
	edits[index] = lineEdit{remove: true}
	return nil
}

// applyLineSpans writes each span into its line. It starts at the right end of a line, so the
// rune offsets of the spans to the left stay valid.
func applyLineSpans(lines []string, spans map[int][]lineSpan) {
	for index, list := range spans {
		slices.SortFunc(list, func(a, b lineSpan) int { return b.from - a.from })
		line := []rune(lines[index])
		for _, span := range list {
			line = []rune(string(line[:span.from]) + span.text + string(line[span.to:]))
		}
		lines[index] = string(line)
	}
}

// applyLineEdits joins lines after it applies edits. A removed line leaves its trailing comment
// on a line of its own. An added line takes the line ending of the line before it.
func applyLineEdits(lines []string, edits map[int]lineEdit) string {
	var out strings.Builder
	for i, line := range lines {
		edit, ok := edits[i]
		if !ok {
			out.WriteString(line)
			continue
		}
		body := strings.TrimRight(line, "\r\n")
		ending := line[len(body):]
		if edit.remove {
			if at := strings.Index(body, " #"); at >= 0 {
				indent := body[:len(body)-len(strings.TrimLeft(body, " "))]
				out.WriteString(indent + body[at+1:] + ending)
			}
			continue
		}
		if ending == "" {
			ending = "\n"
		}
		out.WriteString(body + ending + edit.insert + ending)
	}
	return out.String()
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ BlueprintWriter = (*BaseBlueprintWriter)(nil)
