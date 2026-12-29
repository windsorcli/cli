package presenter_test

import (
	"testing"

	"github.com/windsorcli/cli/internal/presenter"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestIsCI(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"NoVariables", nil, false},
		{"CITrue", map[string]string{"CI": "true"}, true},
		{"CIOne", map[string]string{"CI": "1"}, true},
		{"CIFalse", map[string]string{"CI": "false"}, false},
		{"CIZero", map[string]string{"CI": "0"}, false},
		{"CIEmpty", map[string]string{"CI": ""}, false},
		{"AzurePipelines", map[string]string{"TF_BUILD": "True"}, true},
		{"AzurePipelinesWithCIFalse", map[string]string{"TF_BUILD": "True", "CI": "false"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookup := func(key string) (string, bool) {
				value, ok := tt.env[key]
				return value, ok
			}
			if got := presenter.IsCI(lookup); got != tt.want {
				t.Errorf("expected %v, got %v", tt.want, got)
			}
		})
	}
}

func TestCanPrompt(t *testing.T) {
	t.Run("ReturnsFalseInCI", func(t *testing.T) {
		// Given a CI job
		t.Setenv("CI", "true")

		// When CanPrompt runs
		got := presenter.CanPrompt()

		// Then the command cannot ask
		if got {
			t.Error("expected false, got true")
		}
	})
}
