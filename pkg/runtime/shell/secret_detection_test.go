package shell_test

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestShell_HoldsSecret(t *testing.T) {
	const secret = `p@ss "w<rd> value`
	const multiline = "line-one-secret\nline-two-secret"
	quoted, err := json.Marshal(secret)
	if err != nil {
		t.Fatal(err)
	}

	for name, tt := range map[string]struct {
		text string
		want bool
	}{
		"FindsAPlainSecret":             {"db://" + secret + "@host", true},
		"FindsASecretInJSON":            {`{"k":` + string(quoted) + `}`, true},
		"FindsASecretInAQuery":          {"https://host?p=" + url.QueryEscape(secret), true},
		"FindsASecretInAURLPath":        {"https://host/" + url.PathEscape(secret), true},
		"FindsASecretInHexadecimal":     {"key=" + hex.EncodeToString([]byte(secret)), true},
		"FindsBase64WithNoPrefix":       {"a: " + base64.StdEncoding.EncodeToString([]byte(secret)), true},
		"FindsBase64WithAnOffsetOfOne":  {"a: " + base64.StdEncoding.EncodeToString([]byte("u"+secret+"end")), true},
		"FindsBase64WithAnOffsetOfTwo":  {"a: " + base64.URLEncoding.EncodeToString([]byte("u:"+secret+"end")), true},
		"FindsASecretWithOtherNewlines": {"  line-one-secret\n  line-two-secret\n", true},
		"FindsAShortValueAsAWholeText":  {" 4321\n", true},
		"IgnoresAShortValueInAText":     {"port 43210", false},
		"IgnoresOtherText":              {"plain text", false},
		"IgnoresAnEmptyText":            {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a shell that knows sensitive values
			subject := shell.NewDefaultShell()
			for _, value := range []string{secret, multiline, "4321", ""} {
				subject.RegisterSensitiveValue(value)
			}

			// When it looks for a secret in the text
			got := subject.HoldsSecret(tt.text)

			// Then it finds only the registered values
			if got != tt.want {
				t.Errorf("expected %v for %q, got %v", tt.want, tt.text, got)
			}
		})
	}

	t.Run("FindsAnEncodedRegisteredSecret", func(t *testing.T) {
		// Given a shell with a registered secret and a registered short secret
		subject := shell.NewDefaultShell()
		subject.RegisterSecret("registered-secret")
		subject.RegisterSecret("77")

		// When it looks at the encoded secret and at the short secret
		encoded := subject.HoldsSecret(hex.EncodeToString([]byte("registered-secret")))
		short := subject.HoldsSecret("77")

		// Then it finds both
		if !encoded || !short {
			t.Errorf("expected both secrets, got %v and %v", encoded, short)
		}
	})
}

func TestShell_RegisterSensitiveValue(t *testing.T) {
	t.Run("KeepsTheValueInCommandOutput", func(t *testing.T) {
		// Given a shell with a sensitive value
		subject := shell.NewDefaultShell()
		subject.RegisterSensitiveValue("sensitive-output")

		// When it scrubs a text with the value
		got := subject.ScrubSecrets("value sensitive-output")

		// Then the text does not change
		if got != "value sensitive-output" {
			t.Errorf("expected the same text, got %q", got)
		}
	})
}

func TestShell_ExecCaptureUnscrubbedWithEnv(t *testing.T) {
	setup := func(t *testing.T, runErr error) *shell.DefaultShell {
		t.Helper()
		mocks := setupShellMocks(t)
		mocks.Shims.CmdRun = func(cmd *exec.Cmd) error {
			_, _ = cmd.Stdout.Write([]byte(`{"port":"registered-secret"}`))
			_, _ = cmd.Stderr.Write([]byte("bad value registered-secret"))
			return runErr
		}
		subject := shell.NewDefaultShell()
		subject.SetShims(mocks.Shims)
		subject.RegisterSecret("registered-secret")
		return subject
	}

	t.Run("ReturnsTheOutputWithItsSecrets", func(t *testing.T) {
		// Given a command that prints a registered secret
		subject := setup(t, nil)

		// When the shell captures the output
		out, err := subject.ExecCaptureUnscrubbedWithEnv("test", nil, "arg")

		// Then the output is the text that the command printed
		if err != nil || out != `{"port":"registered-secret"}` {
			t.Errorf("expected the exact output, got %q and %v", out, err)
		}
	})

	t.Run("ScrubsTheError", func(t *testing.T) {
		// Given a command that prints a registered secret and fails
		subject := setup(t, errors.New("exit status 1"))

		// When the shell captures the output
		_, err := subject.ExecCaptureUnscrubbedWithEnv("test", nil, "arg")

		// Then the error has no secret
		if err == nil || strings.Contains(err.Error(), "registered-secret") {
			t.Errorf("expected an error with no secret, got %v", err)
		}
	})
}
