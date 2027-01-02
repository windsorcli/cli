// The session methods manage the session token and the env reset. A .windsor/.session.<token> file
// tells that session's next hook run to reset the environment.

package shell

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// SessionTokenPrefix starts the name of a reset token file.
const SessionTokenPrefix = ".session."

// =============================================================================
// Public Methods
// =============================================================================

// WriteResetToken writes the reset file for WINDSOR_SESSION_TOKEN under .windsor and returns its
// path. With no token in the environment it writes nothing and returns "".
func (s *DefaultShell) WriteResetToken() (string, error) {
	sessionToken := s.shims.Getenv("WINDSOR_SESSION_TOKEN")
	if sessionToken == "" {
		return "", nil
	}

	projectRoot, err := s.GetProjectRoot()
	if err != nil {
		return "", werror.Wrap(err, "error getting project root")
	}

	windsorDir := filepath.Join(projectRoot, ".windsor")
	if err := s.shims.MkdirAll(windsorDir, 0750); err != nil {
		return "", werror.Wrap(err, "error creating .windsor directory")
	}

	sessionFilePath := filepath.Join(windsorDir, SessionTokenPrefix+sessionToken)

	if err := s.shims.WriteFile(sessionFilePath, []byte{}, 0600); err != nil {
		return "", werror.Wrap(err, "error writing reset token file")
	}

	return sessionFilePath, nil
}

// GetSessionToken returns the cached token, else WINDSOR_SESSION_TOKEN, else a new random one. It
// caches the result but doesn't export it.
func (s *DefaultShell) GetSessionToken() (string, error) {
	if s.sessionToken != "" {
		return s.sessionToken, nil
	}

	envToken := s.shims.Getenv("WINDSOR_SESSION_TOKEN")
	if envToken != "" {
		s.sessionToken = envToken
		return envToken, nil
	}

	token, err := s.generateRandomString(7)
	if err != nil {
		return "", werror.Wrap(err, "error generating session token")
	}

	s.sessionToken = token
	return token, nil
}

// CheckResetFlags reports whether this session has a reset file, then removes every .session.* file,
// other sessions' included. With no WINDSOR_SESSION_TOKEN it returns false and removes nothing.
func (s *DefaultShell) CheckResetFlags() (bool, error) {
	envToken := s.shims.Getenv("WINDSOR_SESSION_TOKEN")
	if envToken == "" {
		return false, nil
	}

	projectRoot, err := s.GetProjectRoot()
	if err != nil {
		return false, werror.Wrap(err, "error getting project root")
	}

	windsorDir := filepath.Join(projectRoot, ".windsor")
	tokenFilePath := filepath.Join(windsorDir, ".session."+envToken)

	tokenFileExists := false
	if _, err := s.shims.Stat(tokenFilePath); err == nil {
		tokenFileExists = true
	}

	sessionFiles, err := s.shims.Glob(filepath.Join(windsorDir, SessionTokenPrefix+"*"))
	if err != nil {
		return false, werror.Wrap(err, "error finding session files")
	}

	for _, file := range sessionFiles {
		if err := s.shims.RemoveAll(file); err != nil {
			return false, werror.Wrap(err, "error removing session file %s", file)
		}
	}

	return tokenFileExists, nil
}

// Reset unsets in this process the env vars listed in WINDSOR_MANAGED_ENV, and prints commands that
// unset them and the WINDSOR_MANAGED_ALIAS aliases in the parent shell. quiet suppresses the
// printing.
func (s *DefaultShell) Reset(quiet ...bool) {
	isQuiet := len(quiet) > 0 && quiet[0]
	var managedEnvs []string
	if envStr := s.shims.Getenv("WINDSOR_MANAGED_ENV"); envStr != "" {
		for env := range strings.SplitSeq(envStr, ",") {
			env = strings.TrimSpace(env)
			if env != "" {
				managedEnvs = append(managedEnvs, env)
				os.Unsetenv(env)
			}
		}
	}

	var managedAliases []string
	if aliasStr := s.shims.Getenv("WINDSOR_MANAGED_ALIAS"); aliasStr != "" {
		for alias := range strings.SplitSeq(aliasStr, ",") {
			alias = strings.TrimSpace(alias)
			if alias != "" {
				managedAliases = append(managedAliases, alias)
			}
		}
	}

	if !isQuiet {
		if len(managedEnvs) > 0 {
			s.UnsetEnvs(managedEnvs)
		}
		if len(managedAliases) > 0 {
			s.UnsetAlias(managedAliases)
		}
	}
}

// ResetSessionToken drops the cached token, for tests. WINDSOR_SESSION_TOKEN still applies after.
func (s *DefaultShell) ResetSessionToken() {
	s.sessionToken = ""
}

// =============================================================================
// Private Methods
// =============================================================================

// generateRandomString returns length random alphanumerics drawn through the RandRead shim.
func (s *DefaultShell) generateRandomString(length int) (string, error) {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, length)
	if _, err := s.shims.RandRead(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = charset[int(b[i])%len(charset)]
	}
	return string(b), nil
}
