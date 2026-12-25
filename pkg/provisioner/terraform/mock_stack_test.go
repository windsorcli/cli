package terraform

// The MockStackTest provides test coverage for the MockStack implementation.
// It provides validation of the mock's function field behaviors,
// The MockStackTest ensures proper operation of the test double,
// verifying nil handling and custom function field behaviors.

import (
	"context"
	"fmt"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestMockStack_Up(t *testing.T) {
	t.Parallel()
	mockUpErr := fmt.Errorf("mock up error")

	t.Run("WithFuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a new MockStack with a custom UpFunc that returns an error
		mock := NewMockStack()
		mock.UpFunc = func(blueprint *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, mockUpErr
		}

		// When Up is called
		blueprint := &blueprintv1alpha1.Blueprint{}
		_, err := mock.Up(context.Background(), blueprint)

		// Then the custom error should be returned
		if err != mockUpErr {
			t.Errorf("Expected error = %v, got = %v", mockUpErr, err)
		}
	})

	t.Run("WithNoFuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a new MockStack without a custom UpFunc
		mock := NewMockStack()

		// When Up is called
		blueprint := &blueprintv1alpha1.Blueprint{}
		_, err := mock.Up(context.Background(), blueprint)

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected error = %v, got = %v", nil, err)
		}
	})
}

func TestMockStack_DestroyAll(t *testing.T) {
	t.Parallel()
	mockDownErr := fmt.Errorf("mock down error")

	t.Run("WithFuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a new MockStack with a custom DestroyAllFunc that returns an error
		mock := NewMockStack()
		mock.DestroyAllFunc = func(blueprint *blueprintv1alpha1.Blueprint, continueOnError bool, excludeIDs ...string) (DestroyOutcome, error) {
			return DestroyOutcome{}, mockDownErr
		}

		// When Down is called
		blueprint := &blueprintv1alpha1.Blueprint{}
		_, err := mock.DestroyAll(context.Background(), blueprint, false)

		// Then the custom error should be returned
		if err != mockDownErr {
			t.Errorf("Expected error = %v, got = %v", mockDownErr, err)
		}
	})

	t.Run("WithNoFuncSet", func(t *testing.T) {
		t.Parallel()
		// Given a new MockStack without a custom DestroyAllFunc
		mock := NewMockStack()

		// When Down is called
		blueprint := &blueprintv1alpha1.Blueprint{}
		_, err := mock.DestroyAll(context.Background(), blueprint, false)

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected error = %v, got = %v", nil, err)
		}
	})
}
