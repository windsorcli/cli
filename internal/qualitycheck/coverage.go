// The CoverageChecker measures the black-box test coverage of each package.
// It hides the white-box test files with a go test overlay, and keeps export_test.go.
// It compares each result with the floor of the package and changes no file in the repository.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/windsorcli/cli/internal/werror"
)

// defaultFloor is the floor in percent of a package that has no entry in the floor file.
const defaultFloor = 80

// =============================================================================
// Types
// =============================================================================

// CoverageChecker runs the black-box tests of the packages under one repository root.
type CoverageChecker struct {
	shims *Shims
	root  string
}

// Coverage is the result of one package.
type Coverage struct {
	Package  string
	Percent  float64
	Floor    float64
	Failed   bool
	Measured bool
}

// listedPackage is the part of the go list output that the checker reads.
type listedPackage struct {
	ImportPath  string
	Name        string
	Dir         string
	TestGoFiles []string
	Module      struct{ Path string }
}

// =============================================================================
// Constructor
// =============================================================================

// NewCoverageChecker returns a CoverageChecker for the repository at root.
func NewCoverageChecker(shims *Shims, root string) *CoverageChecker {
	return &CoverageChecker{shims: shims, root: root}
}

// =============================================================================
// Public Methods
// =============================================================================

// Check returns the coverage of each package that has a public API.
// A program in package main and the integration tests have no floor.
func (c *CoverageChecker) Check() ([]Coverage, error) {
	floors, err := c.loadFloors()
	if err != nil {
		return nil, err
	}
	listed, err := c.listPackages()
	if err != nil {
		return nil, err
	}
	overlayDir, err := c.shims.MkdirTemp("", "qualitycheck-*")
	if err != nil {
		return nil, werror.Errorf("creating overlay directory: %w", err)
	}
	defer func() { _ = c.shims.RemoveAll(overlayDir) }()
	overlay, err := c.writeOverlay(overlayDir, listed)
	if err != nil {
		return nil, err
	}

	var results []Coverage
	args := []string{"test", "-overlay=" + overlay, "-cover"}
	for _, pkg := range listed {
		short := strings.TrimPrefix(pkg.ImportPath, pkg.Module.Path+"/")
		floor, ok := floors[short]
		if !ok {
			floor = defaultFloor
		}
		results = append(results, Coverage{Package: short, Floor: floor})
		args = append(args, pkg.ImportPath)
	}
	output, runErr := c.shims.RunGo(c.root, args...)
	parseResults(output, listed, results)
	if runErr != nil && !anyFailed(results) {
		return nil, werror.Errorf("running tests: %w\n%s", runErr, output)
	}
	return results, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// loadFloors reads the floor of each package from the floor file.
func (c *CoverageChecker) loadFloors() (map[string]float64, error) {
	data, err := c.shims.ReadFile(filepath.Join(c.root, floorConfigPath))
	if err != nil {
		return nil, werror.Errorf("reading coverage floors: %w", err)
	}
	var config struct {
		Floors map[string]float64 `yaml:"floors"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, werror.Errorf("parsing %s: %w", floorConfigPath, err)
	}
	return config.Floors, nil
}

// listPackages returns the packages that have a black-box floor.
func (c *CoverageChecker) listPackages() ([]listedPackage, error) {
	output, err := c.shims.RunGo(c.root, "list", "-json=ImportPath,Name,Dir,TestGoFiles,Module", "./...")
	if err != nil {
		return nil, werror.Errorf("listing packages: %w\n%s", err, output)
	}
	var list []listedPackage
	decoder := json.NewDecoder(bytes.NewReader(output))
	for decoder.More() {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); err != nil {
			return nil, werror.Errorf("parsing go list output: %w", err)
		}
		integration := pkg.ImportPath == pkg.Module.Path+"/integration" ||
			strings.HasPrefix(pkg.ImportPath, pkg.Module.Path+"/integration/")
		if pkg.Name != "main" && !integration {
			list = append(list, pkg)
		}
	}
	return list, nil
}

// writeOverlay writes an overlay in dir that removes each white-box test file, and returns its path.
func (c *CoverageChecker) writeOverlay(dir string, listed []listedPackage) (string, error) {
	replace := map[string]string{}
	for _, pkg := range listed {
		for _, name := range pkg.TestGoFiles {
			if name != "export_test.go" {
				replace[filepath.Join(pkg.Dir, name)] = ""
			}
		}
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", werror.Errorf("encoding overlay: %w", err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err := c.shims.WriteFile(path, data, 0o600); err != nil {
		return "", werror.Errorf("writing overlay: %w", err)
	}
	return path, nil
}

// =============================================================================
// Helpers
// =============================================================================

// parseResults reads the go test output into results, which has the order of listed.
func parseResults(output []byte, listed []listedPackage, results []Coverage) {
	index := map[string]int{}
	for i, pkg := range listed {
		index[pkg.ImportPath] = i
	}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		for _, field := range fields {
			i, ok := index[field]
			if !ok {
				continue
			}
			if fields[0] == "FAIL" {
				results[i].Failed = true
			}
			if percent, ok := parsePercent(line); ok {
				results[i].Percent, results[i].Measured = percent, true
			}
		}
	}
}

// parsePercent returns the coverage in a go test result line. A package with no statements has 100.
// The go command prints "[no test files]" without a percent only for such a package.
func parsePercent(line string) (float64, bool) {
	if strings.HasSuffix(strings.TrimSpace(line), "[no test files]") {
		return 100, true
	}
	_, rest, found := strings.Cut(line, "coverage: ")
	if !found {
		return 0, false
	}
	if strings.HasPrefix(rest, "[no statements]") {
		return 100, true
	}
	value, _, found := strings.Cut(rest, "%")
	if !found {
		return 0, false
	}
	percent, err := strconv.ParseFloat(value, 64)
	return percent, err == nil
}

// anyFailed reports whether the tests of at least one package failed.
func anyFailed(results []Coverage) bool {
	for _, result := range results {
		if result.Failed {
			return true
		}
	}
	return false
}

// runCoverage runs the coverage check in root, writes a line for each package, and reports failures.
// A failed test run in a package with a floor of 0 is not a failure.
func runCoverage(shims *Shims, root string, out io.Writer) error {
	results, err := NewCoverageChecker(shims, root).Check()
	if err != nil {
		return err
	}
	var findings []string
	for _, result := range results {
		status := fmt.Sprintf("%.1f%%", result.Percent)
		if result.Failed {
			status = "tests fail without the white-box files"
		}
		if _, err := fmt.Fprintf(out, "%s: %s, floor %g%%\n", result.Package, status, result.Floor); err != nil {
			return werror.Errorf("writing results: %w", err)
		}
		if result.Floor > 0 && (result.Failed || !result.Measured || result.Percent < result.Floor) {
			findings = append(findings, fmt.Sprintf("%s: %s is below the floor of %g%%",
				result.Package, status, result.Floor))
		}
	}
	return report(out, findings)
}
