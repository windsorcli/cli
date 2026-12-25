package shell

import (
	"slices"
	"testing"
)

// TestMergeEnvVars_UnsetMarker checks that the removal marker deletes an inherited key and that
// an empty string does not.
func TestMergeEnvVars_UnsetMarker(t *testing.T) {
	t.Parallel()
	base := []string{"PATH=/bin", "TF_VAR_api_token=secret", "TF_VAR_shared=from-env"}

	merged := mergeEnvVars(base, map[string]string{
		"TF_VAR_api_token": UnsetEnvValue,
		"TF_VAR_blank":     "",
	})

	for _, entry := range merged {
		if len(entry) >= 16 && entry[:16] == "TF_VAR_api_token" {
			t.Errorf("Expected TF_VAR_api_token to be removed, got %v", merged)
		}
	}
	if !slices.Contains(merged, "TF_VAR_shared=from-env") {
		t.Errorf("Expected TF_VAR_shared to stay, got %v", merged)
	}
	if !slices.Contains(merged, "TF_VAR_blank=") {
		t.Errorf("Expected an empty override to stay set, got %v", merged)
	}
}
