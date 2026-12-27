// The exclusions are the packages that the lint rules do not cover yet.
// It provides loadExclusions, which reads them from the golangci-lint configuration.
// The source check skips the same files as golangci-lint, so one list controls both.

package main

import (
	"path/filepath"
	"regexp"

	"github.com/goccy/go-yaml"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Types
// =============================================================================

// exclusions is the list of path patterns that the lint rules skip.
type exclusions []*regexp.Regexp

// lintConfig is the part of the golangci-lint configuration that names exclusions.
type lintConfig struct {
	Linters struct {
		Exclusions struct {
			Rules []struct {
				Path    string   `yaml:"path"`
				Text    string   `yaml:"text"`
				Source  string   `yaml:"source"`
				Linters []string `yaml:"linters"`
			} `yaml:"rules"`
		} `yaml:"exclusions"`
	} `yaml:"linters"`
}

// =============================================================================
// Constructor
// =============================================================================

// loadExclusions returns the path of each rule that excludes a path from all linters.
// Such a rule has the text "." and names no linter and no source line.
func loadExclusions(shims *Shims, root string) (exclusions, error) {
	data, err := shims.ReadFile(filepath.Join(root, lintConfigPath))
	if err != nil {
		return nil, werror.Errorf("reading lint configuration: %w", err)
	}
	var config lintConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, werror.Errorf("parsing %s: %w", lintConfigPath, err)
	}
	var list exclusions
	for _, rule := range config.Linters.Exclusions.Rules {
		if rule.Text != "." || rule.Path == "" || rule.Source != "" || len(rule.Linters) > 0 {
			continue
		}
		pattern, err := regexp.Compile(rule.Path)
		if err != nil {
			return nil, werror.Errorf("parsing exclusion %q: %w", rule.Path, err)
		}
		list = append(list, pattern)
	}
	return list, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// matches reports whether an exclusion covers the slash-separated path rel.
func (e exclusions) matches(rel string) bool {
	for _, pattern := range e {
		if pattern.MatchString(rel) {
			return true
		}
	}
	return false
}
