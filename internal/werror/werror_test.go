package werror_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Test Setup
// =============================================================================

var errLeaf = errors.New("exit status 1")

// =============================================================================
// Test Constructor
// =============================================================================

func TestNew(t *testing.T) {
	t.Run("KeepsTheMessageRemediationAndCause", func(t *testing.T) {
		// Given a message, a remediation, and a cause
		message, remediation := "context value is malformed", "Run windsor set to fix it."

		// When a WindsorError is created
		we := werror.New(message, remediation, errLeaf)

		// Then each field holds its input
		if we.Message != message || we.Remediation != remediation || we.Cause != errLeaf {
			t.Errorf("unexpected fields %+v", we)
		}
	})

	t.Run("ErrorReturnsMessageWithoutCause", func(t *testing.T) {
		// Given a WindsorError with a cause
		we := werror.New("terraform is not installed", "", errLeaf)

		// When its text is read
		text := we.Error()

		// Then only the message is returned
		if text != "terraform is not installed" {
			t.Errorf("expected message only, got %q", text)
		}
	})

	t.Run("AllowsNilCause", func(t *testing.T) {
		// Given a WindsorError with no cause
		we := werror.New("unknown flag", "", nil)

		// When it is unwrapped
		cause := errors.Unwrap(we)

		// Then the cause is nil
		if cause != nil {
			t.Errorf("expected nil cause, got %v", cause)
		}
	})
}

func TestWrap(t *testing.T) {
	t.Run("ReturnsNilForNilError", func(t *testing.T) {
		// Given no error
		var err error

		// When it is wrapped
		wrapped := werror.Wrap(err, "applying %s", "cluster")

		// Then nil is returned
		if wrapped != nil {
			t.Errorf("expected nil, got %v", wrapped)
		}
	})

	t.Run("PrefixesTheFormattedMessage", func(t *testing.T) {
		// Given an error
		err := errLeaf

		// When it is wrapped with a formatted message
		wrapped := werror.Wrap(err, "applying component %s", "cluster")

		// Then the text matches fmt.Errorf wrapping
		if wrapped.Error() != "applying component cluster: exit status 1" {
			t.Errorf("unexpected text %q", wrapped.Error())
		}
	})

	t.Run("KeepsTheChainWalkable", func(t *testing.T) {
		// Given a sentinel inside a WindsorError inside a frame
		we := werror.New("apply failed", "", errLeaf)
		wrapped := werror.Wrap(we, "applying component %s", "cluster")

		// When the chain is inspected
		var got *werror.WindsorError
		found := errors.As(wrapped, &got)

		// Then both the sentinel and the WindsorError are reachable
		if !errors.Is(wrapped, errLeaf) {
			t.Error("expected errors.Is to find the sentinel")
		}
		if !found || got != we {
			t.Error("expected errors.As to find the WindsorError")
		}
	})
}

func TestErrorf(t *testing.T) {
	t.Run("GivesTheTextAndTraceOfFmtErrorf", func(t *testing.T) {
		// Given a format with a %w verb
		want := fmt.Errorf("reading %s: %w", "state", errLeaf)

		// When the error is created
		err := werror.Errorf("reading %s: %w", "state", errLeaf)

		// Then the message and the breadcrumbs are the same as with fmt.Errorf
		if err.Error() != want.Error() {
			t.Errorf("expected %q, got %q", want.Error(), err.Error())
		}
		got := werror.Breadcrumbs(werror.Wrap(err, "planning"))
		if expected := werror.Breadcrumbs(werror.Wrap(want, "planning")); !reflect.DeepEqual(got, expected) {
			t.Errorf("expected %v, got %v", expected, got)
		}
	})

	t.Run("WrapsTheCause", func(t *testing.T) {
		// Given an error that Errorf wraps
		err := werror.Errorf("reading state: %w", errLeaf)

		// Then errors.Is finds the cause
		if !errors.Is(err, errLeaf) {
			t.Errorf("expected %v to wrap %v", err, errLeaf)
		}
	})

	t.Run("KeepsTheOuterWindsorErrorFindable", func(t *testing.T) {
		// Given a WindsorError that Errorf wraps
		we := werror.New("context value is malformed", "", nil)
		err := werror.Errorf("loading: %w", we)

		// Then Find returns it
		if werror.Find(err) != we {
			t.Errorf("expected Find to return %v", we)
		}
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestWindsorError_LogValue(t *testing.T) {
	t.Run("ExpandsToStructuredFields", func(t *testing.T) {
		// Given a JSON logger and a WindsorError
		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		we := werror.New("facet not found", "", nil)

		// When the error is logged as an attribute
		logger.Error("compose failed", "error", we)

		// Then the record holds the message field
		var record struct {
			Error map[string]string `json:"error"`
		}
		if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
			t.Fatalf("expected JSON record, got %q: %v", buf.String(), err)
		}
		want := map[string]string{"message": "facet not found"}
		if !reflect.DeepEqual(record.Error, want) {
			t.Errorf("expected %v, got %v", want, record.Error)
		}
	})

	t.Run("AddsTheRemediationWhenSet", func(t *testing.T) {
		// Given a JSON logger and a WindsorError with a remediation
		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		we := werror.New("facet not found", "Add the facet.", nil)

		// When the error is logged as an attribute
		logger.Error("compose failed", "error", we)

		// Then the record holds the message and remediation fields
		var record struct {
			Error map[string]string `json:"error"`
		}
		if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
			t.Fatalf("expected JSON record, got %q: %v", buf.String(), err)
		}
		want := map[string]string{"message": "facet not found", "remediation": "Add the facet."}
		if !reflect.DeepEqual(record.Error, want) {
			t.Errorf("expected %v, got %v", want, record.Error)
		}
	})
}

func TestBreadcrumbs(t *testing.T) {
	t.Run("ListsFramesOutermostFirst", func(t *testing.T) {
		// Given frames around a WindsorError with a leaf cause
		we := werror.New("terraform apply failed", "", errLeaf)
		err := werror.Wrap(werror.Wrap(we, "running terraform apply"), "applying component cluster")

		// When the breadcrumbs are read
		crumbs := werror.Breadcrumbs(err)

		// Then each frame, the WindsorError message, and the leaf appear in order
		want := []string{"applying component cluster", "running terraform apply", "terraform apply failed", "exit status 1"}
		if !reflect.DeepEqual(crumbs, want) {
			t.Errorf("expected %v, got %v", want, crumbs)
		}
	})

	t.Run("SkipsIntermediateErrorfWraps", func(t *testing.T) {
		// Given an fmt.Errorf wrap between a frame and the leaf
		err := werror.Wrap(fmt.Errorf("reading state: %w", errLeaf), "planning")

		// When the breadcrumbs are read
		crumbs := werror.Breadcrumbs(err)

		// Then the fmt.Errorf text is not repeated
		want := []string{"planning", "exit status 1"}
		if !reflect.DeepEqual(crumbs, want) {
			t.Errorf("expected %v, got %v", want, crumbs)
		}
	})

	t.Run("SkipsAMessageThePreviousEntryContains", func(t *testing.T) {
		// Given a frame around a WindsorError whose message quotes its cause
		we := werror.New("file is not valid YAML: exit status 1", "", errors.New("exit status 1\n"))
		err := werror.Wrap(we, "loading blueprint")

		// When the breadcrumbs are read
		crumbs := werror.Breadcrumbs(err)

		// Then the cause text is not repeated
		want := []string{"loading blueprint", "file is not valid YAML: exit status 1"}
		if !reflect.DeepEqual(crumbs, want) {
			t.Errorf("expected %v, got %v", want, crumbs)
		}
	})

	t.Run("KeepsAMessageThatOnlyStartsThePreviousEntry", func(t *testing.T) {
		// Given a WindsorError whose message starts with the text of its cause
		err := werror.New("exit status 1 from terraform apply", "", errLeaf)

		// When the breadcrumbs are read
		crumbs := werror.Breadcrumbs(err)

		// Then the cause stays in the list
		want := []string{"exit status 1 from terraform apply", "exit status 1"}
		if !reflect.DeepEqual(crumbs, want) {
			t.Errorf("expected %v, got %v", want, crumbs)
		}
	})

	t.Run("ReturnsNothingForNil", func(t *testing.T) {
		// Given no error
		var err error

		// When the breadcrumbs are read
		crumbs := werror.Breadcrumbs(err)

		// Then the list is empty
		if len(crumbs) != 0 {
			t.Errorf("expected no breadcrumbs, got %v", crumbs)
		}
	})
}

func TestFind(t *testing.T) {
	t.Run("ReturnsTheWindsorErrorUnderFramesAndErrorfWraps", func(t *testing.T) {
		// Given a WindsorError under a frame and an fmt.Errorf wrap
		we := werror.New("Apply failed.", "Run windsor plan.", errLeaf)
		err := werror.Wrap(fmt.Errorf("running: %w", we), "applying cluster")

		// When the WindsorError is found
		got := werror.Find(err)

		// Then it is the one in the chain
		if got != we {
			t.Errorf("expected %v, got %v", we, got)
		}
	})

	t.Run("ReturnsTheOutermostWindsorError", func(t *testing.T) {
		// Given a WindsorError whose cause is another WindsorError
		inner := werror.New("Inner failed.", "", errLeaf)
		outer := werror.New("Outer failed.", "", inner)

		// When the WindsorError is found
		got := werror.Find(outer)

		// Then the outer one is returned
		if got != outer {
			t.Errorf("expected the outer error, got %v", got)
		}
	})

	t.Run("DoesNotLookInsideAJoinedError", func(t *testing.T) {
		// Given two WindsorErrors joined under a frame
		err := werror.Wrap(errors.Join(werror.New("First failed.", "", nil), werror.New("Second failed.", "", nil)), "2 deletes failed")

		// When a WindsorError is looked up
		got := werror.Find(err)

		// Then none is returned, so the full text of the join stays visible
		if got != nil {
			t.Errorf("expected nil, got %v", got)
		}
	})

	t.Run("ReturnsNilWithoutAWindsorError", func(t *testing.T) {
		// Given a frame around a plain error, and no error
		err := werror.Wrap(errLeaf, "applying cluster")

		// When a WindsorError is looked up in each
		found, foundNil := werror.Find(err), werror.Find(nil)

		// Then none is returned
		if found != nil || foundNil != nil {
			t.Errorf("expected nil, got %v and %v", found, foundNil)
		}
	})
}

func TestMapText(t *testing.T) {
	hide := func(text string) string { return strings.ReplaceAll(text, "secret", "***") }

	t.Run("MapsEachTextAndKeepsTheChain", func(t *testing.T) {
		// Given a chain with the same word in each error
		inner := werror.New("Message secret.", "Remove secret.", errors.New("leaf secret"))
		err := fmt.Errorf("outer secret: %w", werror.Wrap(inner, "frame secret"))

		// When the text is mapped
		got := werror.MapText(err, hide)

		// Then each text changes, and Find and Breadcrumbs still read the chain
		if got.Error() != "outer ***: frame ***: Message ***." {
			t.Errorf("unexpected text %q", got)
		}
		if found := werror.Find(got); found == nil || found.Remediation != "Remove ***." {
			t.Errorf("expected the mapped WindsorError, got %v", found)
		}
		if crumbs := strings.Join(werror.Breadcrumbs(got), "|"); crumbs != "frame ***|Message ***.|leaf ***" {
			t.Errorf("unexpected breadcrumbs %q", crumbs)
		}
	})

	t.Run("KeepsAnUnchangedCause", func(t *testing.T) {
		// Given a frame that changes around a cause that does not
		err := werror.Wrap(errLeaf, "frame secret")

		// When the text is mapped
		got := werror.MapText(err, hide)

		// Then the cause is still the same error
		if !errors.Is(got, errLeaf) {
			t.Errorf("expected the chain to hold the cause, got %#v", got)
		}
	})

	t.Run("ReturnsTheSameErrorWhenNoTextChanges", func(t *testing.T) {
		// Given an error without the word, and no error
		err := werror.Wrap(errLeaf, "applying cluster")

		// When the text of each is mapped
		got, gotNil := werror.MapText(err, hide), werror.MapText(nil, hide)

		// Then the results are the originals
		if got != err || gotNil != nil {
			t.Errorf("expected the originals, got %v and %v", got, gotNil)
		}
	})
}
