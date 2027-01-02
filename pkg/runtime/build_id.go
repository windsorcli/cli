// Build IDs for a project, in YYMMDD.RANDOM.COUNTER format, stored in .windsor/.build-id. The counter
// goes up within a day and restarts with a new random part on a new day.

package runtime

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// buildIDPath is relative to the project root
const buildIDPath = ".windsor/.build-id"

// corruptBuildIDHint says how to replace a build ID file that doesn't parse
const corruptBuildIDHint = "Delete .windsor/.build-id, then run 'windsor build-id --new'."

// =============================================================================
// Public Methods
// =============================================================================

// GetBuildID returns the stored build ID, or "" if there's no file. It never generates one, but it
// does create the project root if that's missing.
func (rt *Runtime) GetBuildID() (string, error) {
	projectRoot := rt.ProjectRoot

	if err := rt.Shims.MkdirAll(projectRoot, 0750); err != nil {
		return "", werror.Wrap(err, "failed to create project root directory")
	}

	root, err := rt.Shims.OpenRoot(projectRoot)
	if err != nil {
		return "", werror.Wrap(err, "failed to open project root")
	}
	if root == nil {
		return "", fmt.Errorf("failed to open project root: root is nil")
	}
	defer root.Close()

	if _, err := root.Stat(buildIDPath); os.IsNotExist(err) {
		return "", nil
	}

	data, err := root.ReadFile(buildIDPath)
	if err != nil {
		return "", werror.New("failed to read build ID file",
			"Check that you have read permission on .windsor/.build-id in the project root.", err)
	}

	return strings.TrimSpace(string(data)), nil
}

// GenerateBuildID writes the next build ID to .windsor/.build-id and returns it. An existing file that
// doesn't parse is an error and isn't overwritten.
func (rt *Runtime) GenerateBuildID() (string, error) {
	newBuildID, err := rt.generateBuildID()
	if err != nil {
		return "", werror.Wrap(err, "failed to generate build ID")
	}

	if err := rt.writeBuildIDToFile(newBuildID); err != nil {
		return "", werror.Wrap(err, "failed to set build ID")
	}

	return newBuildID, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// generateBuildID returns the next build ID without writing it. It follows on from the stored one, or
// starts at counter 1 if there's none.
func (rt *Runtime) generateBuildID() (string, error) {
	now := time.Now()
	datePart := fmt.Sprintf("%02d%02d%02d", now.Year()%100, int(now.Month()), now.Day())

	existingBuildID, err := rt.GetBuildID()
	if err != nil {
		return "", werror.Wrap(err, "failed to get existing build ID")
	}
	if existingBuildID != "" {
		return rt.incrementBuildID(existingBuildID, datePart)
	}

	random, err := rand.Int(rand.Reader, big.NewInt(1000))
	if err != nil {
		return "", werror.Wrap(err, "failed to generate random number")
	}

	return fmt.Sprintf("%s.%03d.1", datePart, random.Int64()), nil
}

// incrementBuildID bumps the counter, or starts over with a new random part if the date changed. Only
// the dot count and the counter are validated.
func (rt *Runtime) incrementBuildID(existingBuildID, currentDate string) (string, error) {
	parts := strings.Split(existingBuildID, ".")
	if len(parts) != 3 {
		return "", werror.New(fmt.Sprintf("invalid build ID format: %s", existingBuildID), corruptBuildIDHint, nil)
	}

	existingDate := parts[0]
	existingRandom := parts[1]
	existingCounter, err := strconv.Atoi(parts[2])
	if err != nil {
		return "", werror.New(fmt.Sprintf("invalid counter component: %s", parts[2]), corruptBuildIDHint, nil)
	}

	if existingDate != currentDate {
		random, err := rand.Int(rand.Reader, big.NewInt(1000))
		if err != nil {
			return "", werror.Wrap(err, "failed to generate random number")
		}
		return fmt.Sprintf("%s.%03d.1", currentDate, random.Int64()), nil
	}

	existingCounter++
	return fmt.Sprintf("%s.%s.%d", existingDate, existingRandom, existingCounter), nil
}

// writeBuildIDToFile overwrites .windsor/.build-id with buildID, creating the project root and
// .windsor as needed.
func (rt *Runtime) writeBuildIDToFile(buildID string) error {
	projectRoot := rt.ProjectRoot

	if err := rt.Shims.MkdirAll(projectRoot, 0750); err != nil {
		return werror.Wrap(err, "failed to create project root directory")
	}

	root, err := rt.Shims.OpenRoot(projectRoot)
	if err != nil {
		return werror.Wrap(err, "failed to open project root")
	}
	if root == nil {
		return fmt.Errorf("failed to open project root: root is nil")
	}
	defer root.Close()

	if err := root.MkdirAll(".windsor", 0750); err != nil {
		return werror.Wrap(err, "failed to create build ID directory")
	}

	if err := root.WriteFile(buildIDPath, []byte(buildID), 0600); err != nil {
		return werror.New("failed to write build ID file",
			"Check that you have write permission on .windsor in the project root.", err)
	}
	return nil
}
