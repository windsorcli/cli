// The SourceChecker checks the source files that no exclusion covers.
// It reports long function headers and comments in function bodies from the syntax tree.
// It reports package variables of a function type from the type information.

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"golang.org/x/tools/go/packages"
)

// maxHeaderLines is the largest number of lines in a function header comment.
const maxHeaderLines = 4

// =============================================================================
// Types
// =============================================================================

// SourceChecker checks the source files under one repository root.
type SourceChecker struct {
	shims      *Shims
	root       string
	exclusions exclusions
}

// =============================================================================
// Constructor
// =============================================================================

// NewSourceChecker returns a SourceChecker that skips the excluded paths of the lint configuration.
func NewSourceChecker(shims *Shims, root string) (*SourceChecker, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, werror.Errorf("resolving root: %w", err)
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return nil, werror.Errorf("resolving root: %w", err)
	}
	list, err := loadExclusions(shims, abs)
	if err != nil {
		return nil, err
	}
	return &SourceChecker{shims: shims, root: abs, exclusions: list}, nil
}

// =============================================================================
// Public Methods
// =============================================================================

// Check returns one "path:line: message" finding for each broken rule, sorted by text.
func (c *SourceChecker) Check() ([]string, error) {
	findings, err := c.checkComments()
	if err != nil {
		return nil, err
	}
	variables, err := c.checkFunctionVariables()
	if err != nil {
		return nil, err
	}
	findings = append(findings, variables...)
	slices.Sort(findings)
	return findings, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// checkComments parses each Go file, on each build platform, and checks its comments.
// It skips hidden directories, testdata, and vendor.
func (c *SourceChecker) checkComments() ([]string, error) {
	var findings []string
	err := c.shims.WalkDir(c.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != c.root && skippedDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, ok := c.relative(path)
		if !ok || !strings.HasSuffix(rel, ".go") || c.exclusions.matches(rel) {
			return nil
		}
		found, err := c.checkFile(path, rel)
		findings = append(findings, found...)
		return err
	})
	if err != nil {
		return nil, werror.Errorf("checking comments: %w", err)
	}
	return findings, nil
}

// checkFile checks the headers of one file, and the body comments when it is not a test file.
// Test files keep their Given, When, and Then comments.
func (c *SourceChecker) checkFile(path, rel string) ([]string, error) {
	src, err := c.shims.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	findings := checkHeaders(fset, file)
	if !strings.HasSuffix(rel, "_test.go") {
		findings = append(findings, checkBodies(fset, file)...)
	}
	return findings, nil
}

// checkFunctionVariables type-checks the packages of this platform and reports function variables.
// Test files are not part of the load.
func (c *SourceChecker) checkFunctionVariables() ([]string, error) {
	cfg := &packages.Config{Dir: c.root, Mode: packages.NeedName | packages.NeedTypes | packages.NeedSyntax}
	pkgs, err := c.shims.LoadPackages(cfg, "./...")
	if err != nil {
		return nil, werror.Errorf("loading packages: %w", err)
	}
	var findings []string
	for _, pkg := range pkgs {
		if len(pkg.Errors) > 0 {
			return nil, werror.Errorf("loading %s: %w", pkg.PkgPath, pkg.Errors[0])
		}
		scope := pkg.Types.Scope()
		for _, name := range scope.Names() {
			variable, ok := scope.Lookup(name).(*types.Var)
			if !ok {
				continue
			}
			if _, isFunc := variable.Type().Underlying().(*types.Signature); !isFunc {
				continue
			}
			position := pkg.Fset.Position(variable.Pos())
			rel, ok := c.relative(position.Filename)
			if !ok || c.exclusions.matches(rel) {
				continue
			}
			findings = append(findings, fmt.Sprintf(
				"%s:%d: package variable %s has a function type, so put it on a shims struct",
				rel, position.Line, name))
		}
	}
	return findings, nil
}

// relative returns path relative to the root with slashes, and false when path is outside the root.
func (c *SourceChecker) relative(path string) (string, bool) {
	rel, err := filepath.Rel(c.root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// =============================================================================
// Helpers
// =============================================================================

// runSource runs the source check in root and writes the findings to out.
func runSource(shims *Shims, root string, out io.Writer) error {
	checker, err := NewSourceChecker(shims, root)
	if err != nil {
		return err
	}
	findings, err := checker.Check()
	if err != nil {
		return err
	}
	return report(out, findings)
}

// skippedDir reports whether the Go tool ignores a directory with this name.
func skippedDir(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor"
}

// checkHeaders reports each function header comment with more than maxHeaderLines lines.
// Directive lines do not count.
func checkHeaders(fset *token.FileSet, file *ast.File) []string {
	var findings []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Doc == nil {
			continue
		}
		lines := 0
		for _, comment := range fn.Doc.List {
			if !isDirective(comment.Text) {
				lines += strings.Count(comment.Text, "\n") + 1
			}
		}
		if lines > maxHeaderLines {
			position := fset.Position(fn.Pos())
			findings = append(findings, fmt.Sprintf("%s:%d: header of %s has %d lines, and the limit is %d",
				position.Filename, position.Line, fn.Name.Name, lines, maxHeaderLines))
		}
	}
	return findings
}

// checkBodies reports each comment inside a function body, except a tool directive.
func checkBodies(fset *token.FileSet, file *ast.File) []string {
	var bodies []*ast.BlockStmt
	ast.Inspect(file, func(node ast.Node) bool {
		switch fn := node.(type) {
		case *ast.FuncDecl:
			if fn.Body != nil {
				bodies = append(bodies, fn.Body)
			}
		case *ast.FuncLit:
			bodies = append(bodies, fn.Body)
		}
		return true
	})
	var findings []string
	for _, group := range file.Comments {
		for _, comment := range group.List {
			inBody := slices.ContainsFunc(bodies, func(body *ast.BlockStmt) bool {
				return comment.Pos() > body.Lbrace && comment.Pos() < body.Rbrace
			})
			if !inBody || isDirective(comment.Text) {
				continue
			}
			position := fset.Position(comment.Pos())
			findings = append(findings, fmt.Sprintf(
				"%s:%d: comment in a function body, so move it to the function header",
				position.Filename, position.Line))
			break
		}
	}
	return findings
}

// isDirective reports whether the comment is a directive for golangci-lint, the Go tools, or gosec.
func isDirective(text string) bool {
	return strings.HasPrefix(text, "//nolint") || strings.HasPrefix(text, "//go:") ||
		strings.HasPrefix(strings.TrimLeft(text, "/ "), "#nosec")
}
