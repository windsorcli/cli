package evaluator_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
)

// =============================================================================
// Helper Function Tests
// =============================================================================

func TestFileHelper(t *testing.T) {
	t.Run("FileFunctionWithValidPath", func(t *testing.T) {
		tmpDir := t.TempDir()
		subject := evaluator.NewExpressionEvaluator(config.NewMockConfigHandler(), tmpDir, "")
		testFile := filepath.Join(tmpDir, "test.txt")
		os.WriteFile(testFile, []byte("file content"), 0644)

		facetPath := filepath.Join(tmpDir, "facet.yaml")

		result, err := subject.Evaluate(`${file("test.txt")}`, facetPath, nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "file content" {
			t.Errorf("Expected result to be 'file content', got '%v'", result)
		}
	})

	t.Run("FileFunctionWithInvalidArguments", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${file("path1", "path2")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid arguments, got nil")
		}
	})

	t.Run("FileFunctionWithNonStringArgument", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${file(42)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-string argument, got nil")
		}
	})
}

func TestYamlStringHelper(t *testing.T) {
	t.Run("YamlStringWithOneArgMarshalsToYAMLString", func(t *testing.T) {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"obj": map[string]any{"a": 1, "b": "two"}}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")

		result, err := subject.Evaluate(`${yamlString(obj)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		str, ok := result.(string)
		if !ok {
			t.Fatalf("Expected string result, got %T", result)
		}
		if !strings.Contains(str, "a: 1") || !strings.Contains(str, "b: two") {
			t.Errorf("Expected YAML string with a and b, got %q", str)
		}
	})

	t.Run("YamlStringWithInvalidArgumentCount", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${yamlString()}`, "", nil, false)
		if err == nil {
			t.Fatal("Expected error for zero arguments")
		}
		_, err = subject.Evaluate(`${yamlString("a", "b", "c")}`, "", nil, false)
		if err == nil {
			t.Fatal("Expected error for three arguments")
		}
	})
}

func TestJsonStringHelper(t *testing.T) {
	t.Run("JsonStringWithOneArgMarshalsToJSONString", func(t *testing.T) {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"obj": map[string]any{"a": 1, "b": "two"}}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")

		result, err := subject.Evaluate(`${jsonString(obj)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		str, ok := result.(string)
		if !ok {
			t.Fatalf("Expected string result, got %T", result)
		}
		if !strings.Contains(str, `"a":1`) && !strings.Contains(str, `"a": 1`) {
			t.Errorf("Expected JSON string with a and b, got %q", str)
		}
	})

	t.Run("JsonStringWithInvalidArgumentCount", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${jsonString()}`, "", nil, false)
		if err == nil {
			t.Fatal("Expected error for zero arguments")
		}
		_, err = subject.Evaluate(`${jsonString("a", "b")}`, "", nil, false)
		if err == nil {
			t.Fatal("Expected error for two arguments")
		}
	})

	t.Run("JsonStringWithListProducesJSONArray", func(t *testing.T) {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"paths": []any{"/var/mnt/longhorn", "/var/mnt/data"}}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")

		result, err := subject.Evaluate(`${jsonString(paths)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		str, ok := result.(string)
		if !ok {
			t.Fatalf("Expected string result, got %T", result)
		}
		if str != `["/var/mnt/longhorn","/var/mnt/data"]` {
			t.Errorf("Expected JSON array string, got %q", str)
		}
	})
}

func TestJsonStringWithMapExpr(t *testing.T) {
	t.Run("JsonStringWithMapLiteralInMapExpr", func(t *testing.T) {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"paths": []any{"/var/mnt/longhorn", "/var/mnt/data"}}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")

		result, err := subject.Evaluate(`${jsonString(map(paths, fromPairs([["path", #], ["allowScheduling", true]])))}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		str, ok := result.(string)
		if !ok {
			t.Fatalf("Expected string result, got %T", result)
		}
		t.Logf("Result: %s", str)
		if !strings.Contains(str, "/var/mnt/longhorn") {
			t.Errorf("Expected JSON with disk path, got %q", str)
		}
	})
}

func TestStringHelper(t *testing.T) {
	t.Run("StringWithMapReturnsYAMLString", func(t *testing.T) {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"patch": map[string]any{"cluster": map[string]any{"allowSchedulingOnControlPlanes": nil}}}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")

		result, err := subject.Evaluate(`${string(patch)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		str, ok := result.(string)
		if !ok {
			t.Fatalf("Expected string result, got %T", result)
		}
		if strings.Contains(str, "map[") {
			t.Errorf("string(map) must produce YAML, not Go %%v format; got %q", str)
		}
		if !strings.Contains(str, "cluster:") || !strings.Contains(str, "allowSchedulingOnControlPlanes") {
			t.Errorf("Expected YAML string with cluster and allowSchedulingOnControlPlanes, got %q", str)
		}
	})

	t.Run("StringWithScalarReturnsSprint", func(t *testing.T) {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"n": 42}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")

		result, err := subject.Evaluate(`${string(n)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != "42" {
			t.Errorf("Expected \"42\", got %q", result)
		}
	})
}

func TestSplitHelper(t *testing.T) {
	t.Run("SplitFunction", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${split("a,b,c", ",")}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		resultArray, ok := result.([]any)
		if !ok {
			t.Fatalf("Expected result to be an array, got %T", result)
		}

		if len(resultArray) != 3 {
			t.Errorf("Expected result to have 3 elements, got %d", len(resultArray))
		}

		if resultArray[0] != "a" || resultArray[1] != "b" || resultArray[2] != "c" {
			t.Errorf("Expected result to be ['a', 'b', 'c'], got %v", resultArray)
		}
	})

	t.Run("SplitFunctionWithInvalidArguments", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${split("a,b")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid arguments, got nil")
		}
	})

	t.Run("SplitFunctionWithNonStringArguments", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${split(42, ",")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-string arguments, got nil")
		}
	})
}

func TestSha256Helper(t *testing.T) {
	t.Run("ReturnsTheDigestInLowercaseHex", func(t *testing.T) {
		cases := map[string]struct{ expression, want string }{
			"Text":  {`${sha256("abc")}`, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
			"Empty": {`${sha256("")}`, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
			"YAMLText": {
				`${sha256("customization:\n    systemExtensions:\n        officialExtensions:\n            - siderolabs/vmtoolsd-guest-agent\n")}`,
				"903b2da78f99adef03cbbd4df6714563823f63218508800751560d3bc3557e40",
			},
		}
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				// Given an evaluator
				subject, _, _, _ := setupEvaluatorTest(t)

				// When an expression calls sha256()
				result, err := subject.Evaluate(tc.expression, "", nil, false)

				// Then the result is the digest of the string
				if err != nil {
					t.Fatalf("Expected no error, got: %v", err)
				}
				if result != tc.want {
					t.Errorf("Expected %q, got %v", tc.want, result)
				}
			})
		}
	})

	t.Run("RejectsInvalidArguments", func(t *testing.T) {
		for name, expression := range map[string]string{
			"NoArgument":   `${sha256()}`,
			"TwoArguments": `${sha256("a", "b")}`,
			"Number":       `${sha256(42)}`,
		} {
			t.Run(name, func(t *testing.T) {
				// Given an evaluator
				subject, _, _, _ := setupEvaluatorTest(t)

				// When an expression calls sha256() with invalid arguments
				_, err := subject.Evaluate(expression, "", nil, false)

				// Then the evaluator returns an error
				if err == nil {
					t.Fatal("Expected an error, got nil")
				}
			})
		}
	})

	t.Run("DoesNotHashAnUnresolvedExpression", func(t *testing.T) {
		// Given a scope value that holds an unresolved expression
		subject, _, _, _ := setupEvaluatorTest(t)
		scope := map[string]any{"text": "id-${later}"}

		// When sha256() gets that value, with and without deferred evaluation
		kept, keptErr := subject.Evaluate("${sha256(text)}", "", scope, false)
		_, deferredErr := subject.Evaluate("${sha256(text)}", "", scope, true)

		// Then the first pass keeps the expression, and the last pass returns an error
		if keptErr != nil || !evaluator.ContainsExpression(kept) {
			t.Errorf("Expected the expression to stay, got %v and error %v", kept, keptErr)
		}
		if deferredErr == nil {
			t.Error("Expected an error in the last pass, got nil")
		}
	})

	t.Run("RefusesALiteralPlaceholder", func(t *testing.T) {
		// Given a scope value that holds a shell script with a variable
		subject, _, _, _ := setupEvaluatorTest(t)
		scope := map[string]any{"script": "cd ${HOME}\n"}

		// When sha256() gets the script in the last pass
		_, err := subject.Evaluate("${sha256(script)}", "", scope, true)

		// Then the error says that Windsor did not resolve the expression
		if err == nil || !strings.Contains(err.Error(), "did not resolve") {
			t.Errorf("Expected an error about an unresolved expression, got %v", err)
		}
	})
}

func TestEnvHelper(t *testing.T) {
	t.Run("ReturnsValueWhenSet", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)
		t.Setenv("WINDSOR_TEST_ENV_TOKEN", "s3cr3t")

		result, err := subject.Evaluate(`${env("WINDSOR_TEST_ENV_TOKEN")}`, "", nil, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != "s3cr3t" {
			t.Errorf("Expected env value 's3cr3t', got '%v'", result)
		}
	})

	t.Run("ReturnsNilWhenUnsetSoCoalesceApplies", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		// The variable is never set, so env() resolves to nil and the ?? default is used.
		result, err := subject.Evaluate(`${env("WINDSOR_TEST_ENV_DEFINITELY_ABSENT") ?? "fallback"}`, "", nil, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != "fallback" {
			t.Errorf("Expected coalesce fallback 'fallback' for unset var, got '%v'", result)
		}
	})

	t.Run("PreservesExplicitEmptyStringDistinctFromUnset", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)
		t.Setenv("WINDSOR_TEST_ENV_EMPTY", "")

		// A set-but-empty var is a real value, so ?? does not fall through to the default.
		result, err := subject.Evaluate(`${env("WINDSOR_TEST_ENV_EMPTY") ?? "fallback"}`, "", nil, false)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if result != "" {
			t.Errorf("Expected set-but-empty var to resolve to '', got '%v'", result)
		}
	})

	t.Run("ErrorsOnNonStringArgument", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${env(42)}`, "", nil, false)
		if err == nil {
			t.Fatal("Expected error for non-string argument, got nil")
		}
	})
}

func TestCidrHostHelper(t *testing.T) {
	t.Run("CidrHostWithValidInput", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrhost("10.5.0.0/16", 10)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "10.5.0.10" {
			t.Errorf("Expected result to be '10.5.0.10', got '%v'", result)
		}
	})

	t.Run("CidrHostWithHostnumZero", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrhost("192.168.1.0/24", 0)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "192.168.1.0" {
			t.Errorf("Expected result to be '192.168.1.0', got '%v'", result)
		}
	})

	t.Run("CidrHostWithInvalidArguments", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrhost("10.5.0.0/16")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid arguments, got nil")
		}
	})

	t.Run("CidrHostWithNonStringPrefix", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrhost(42, 10)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-string prefix, got nil")
		}
	})

	t.Run("CidrHostWithNonNumberHostnum", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrhost("10.5.0.0/16", "10")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-number hostnum, got nil")
		}
	})

	t.Run("CidrHostWithInvalidCIDR", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrhost("invalid", 10)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid CIDR, got nil")
		}
	})

	t.Run("CidrHostWithOutOfRangeHostnum", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrhost("10.5.0.0/16", 65536)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for out of range hostnum, got nil")
		}
	})

	t.Run("CidrHostWithIPv6", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrhost("2001:db8::/96", 1)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if !strings.Contains(result.(string), "2001:db8::") {
			t.Errorf("Expected result to contain '2001:db8::', got '%v'", result)
		}
	})

	t.Run("CidrHostWithIPv6Slash64", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrhost("2001:db8::/64", 0)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error for /64 network with hostnum 0, got: %v", err)
		}

		if !strings.Contains(result.(string), "2001:db8::") {
			t.Errorf("Expected result to contain '2001:db8::', got '%v'", result)
		}
	})

	t.Run("CidrHostWithIPv6OutOfRange", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrhost("2001:db8::/128", 2)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for IPv6 out of range hostnum, got nil")
		}
	})

	t.Run("CidrHostWithHostnumExceedingMaxUint32", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrhost("10.0.0.0/8", 4294967296)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for hostnum exceeding MaxUint32, got nil")
		}
		if !strings.Contains(err.Error(), "out of range for IPv4 address") {
			t.Errorf("Expected error message about out of range, got: %v", err)
		}
	})

	t.Run("CidrHostWithOverflowDetection", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrhost("255.255.255.0/24", 256)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for overflow, got nil")
		}
		if !strings.Contains(err.Error(), "causes overflow") {
			t.Errorf("Expected error message about overflow, got: %v", err)
		}
	})
}

func TestCidrSubnetHelper(t *testing.T) {
	t.Run("CidrSubnetWithValidInput", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnet("10.5.0.0/16", 8, 1)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "10.5.1.0/24" {
			t.Errorf("Expected result to be '10.5.1.0/24', got '%v'", result)
		}
	})

	t.Run("CidrSubnetWithNetnumZero", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnet("10.0.0.0/8", 8, 0)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "10.0.0.0/16" {
			t.Errorf("Expected result to be '10.0.0.0/16', got '%v'", result)
		}
	})

	t.Run("CidrSubnetWithInvalidArguments", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet("10.5.0.0/16", 8)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid arguments, got nil")
		}
	})

	t.Run("CidrSubnetWithNonStringPrefix", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet(42, 8, 1)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-string prefix, got nil")
		}
	})

	t.Run("CidrSubnetWithNonNumberNewbits", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet("10.5.0.0/16", "8", 1)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-number newbits, got nil")
		}
	})

	t.Run("CidrSubnetWithInvalidCIDR", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet("invalid", 8, 1)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid CIDR, got nil")
		}
	})

	t.Run("CidrSubnetWithInvalidNewbits", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet("10.5.0.0/16", 17, 1)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid newbits, got nil")
		}
	})

	t.Run("CidrSubnetWithOutOfRangeNetnum", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet("10.5.0.0/16", 8, 256)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for out of range netnum, got nil")
		}
	})

	t.Run("CidrSubnetWithIPv6", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnet("2001:db8::/64", 16, 256)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if !strings.Contains(result.(string), "2001:db8") {
			t.Errorf("Expected result to contain '2001:db8', got '%v'", result)
		}
		if !strings.Contains(result.(string), "/80") {
			t.Errorf("Expected result to contain '/80', got '%v'", result)
		}
	})

	t.Run("CidrSubnetWithLargeNewbits", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnet("2001:db8::/32", 64, 0)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error for /32 network with newbits=64 and netnum=0, got: %v", err)
		}

		if !strings.Contains(result.(string), "2001:db8") {
			t.Errorf("Expected result to contain '2001:db8', got '%v'", result)
		}
		if !strings.Contains(result.(string), "/96") {
			t.Errorf("Expected result to contain '/96', got '%v'", result)
		}
	})

	t.Run("CidrSubnetWithNonCanonicalCIDR", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnet("10.5.3.7/16", 8, 1)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "10.5.1.0/24" {
			t.Errorf("Expected result to be '10.5.1.0/24' (using network base address), got '%v'", result)
		}
	})

	t.Run("CidrSubnetWithOffsetExceedingMaxUint32", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet("0.0.0.0/0", 0, 1)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for offset exceeding MaxUint32, got nil")
		}
		if !strings.Contains(err.Error(), "out of range for IPv4 address") {
			t.Errorf("Expected error message about out of range, got: %v", err)
		}
	})

	t.Run("CidrSubnetWithOverflowDetection", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet("255.255.255.0/24", 0, 1)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for overflow, got nil")
		}
		if !strings.Contains(err.Error(), "causes overflow") {
			t.Errorf("Expected error message about overflow, got: %v", err)
		}
	})

	t.Run("CidrSubnetWithIPv6OffsetOverflow", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnet("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ff00/120", 0, 1)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for IPv6 offset overflow, got nil")
		}
		if !strings.Contains(err.Error(), "too large") {
			t.Errorf("Expected error message about offset being too large, got: %v", err)
		}
	})
}

func TestCidrSubnetsHelper(t *testing.T) {
	t.Run("CidrSubnetsWithValidInput", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnets("10.5.0.0/16", 8, 8)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		resultArray, ok := result.([]any)
		if !ok {
			t.Fatalf("Expected result to be []any, got %T", result)
		}

		if len(resultArray) != 2 {
			t.Fatalf("Expected result to have 2 elements, got %d", len(resultArray))
		}

		if resultArray[0] != "10.5.0.0/24" {
			t.Errorf("Expected result[0] to be '10.5.0.0/24', got '%v'", resultArray[0])
		}

		if resultArray[1] != "10.5.1.0/24" {
			t.Errorf("Expected result[1] to be '10.5.1.0/24', got '%v'", resultArray[1])
		}
	})

	t.Run("CidrSubnetsWithSingleSubnet", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnets("10.0.0.0/8", 8)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		resultArray, ok := result.([]any)
		if !ok {
			t.Fatalf("Expected result to be []any, got %T", result)
		}

		if len(resultArray) != 1 {
			t.Fatalf("Expected result to have 1 element, got %d", len(resultArray))
		}

		if resultArray[0] != "10.0.0.0/16" {
			t.Errorf("Expected result[0] to be '10.0.0.0/16', got '%v'", resultArray[0])
		}
	})

	t.Run("CidrSubnetsWithInvalidArguments", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnets("10.5.0.0/16")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid arguments, got nil")
		}
	})

	t.Run("CidrSubnetsWithNonStringPrefix", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnets(42, 8)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-string prefix, got nil")
		}
	})

	t.Run("CidrSubnetsWithNonNumberNewbits", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnets("10.5.0.0/16", "8")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-number newbits, got nil")
		}
	})

	t.Run("CidrSubnetsWithInvalidCIDR", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnets("invalid", 8)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid CIDR, got nil")
		}
	})

	t.Run("CidrSubnetsWithIPv6", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnets("2001:db8::/64", 16, 16)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		resultArray, ok := result.([]any)
		if !ok {
			t.Fatalf("Expected result to be []any, got %T", result)
		}

		if len(resultArray) != 2 {
			t.Fatalf("Expected result to have 2 elements, got %d", len(resultArray))
		}

		if !strings.Contains(resultArray[0].(string), "2001:db8") {
			t.Errorf("Expected result[0] to contain '2001:db8', got '%v'", resultArray[0])
		}
		if !strings.Contains(resultArray[1].(string), "2001:db8") {
			t.Errorf("Expected result[1] to contain '2001:db8', got '%v'", resultArray[1])
		}
	})

	t.Run("CidrSubnetsWithDifferentSizes", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnets("10.0.0.0/8", 4, 8)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		resultArray, ok := result.([]any)
		if !ok {
			t.Fatalf("Expected result to be []any, got %T", result)
		}

		if len(resultArray) != 2 {
			t.Fatalf("Expected result to have 2 elements, got %d", len(resultArray))
		}

		if resultArray[0] != "10.0.0.0/12" {
			t.Errorf("Expected result[0] to be '10.0.0.0/12', got '%v'", resultArray[0])
		}

		if resultArray[1] != "10.16.0.0/16" {
			t.Errorf("Expected result[1] to be '10.16.0.0/16', got '%v'", resultArray[1])
		}
	})

	t.Run("CidrSubnetsWithNonCanonicalCIDR", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrsubnets("10.5.3.7/16", 8, 8)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		resultArray, ok := result.([]any)
		if !ok {
			t.Fatalf("Expected result to be []any, got %T", result)
		}

		if len(resultArray) != 2 {
			t.Fatalf("Expected result to have 2 elements, got %d", len(resultArray))
		}

		if resultArray[0] != "10.5.0.0/24" {
			t.Errorf("Expected result[0] to be '10.5.0.0/24' (using network base address), got '%v'", resultArray[0])
		}

		if resultArray[1] != "10.5.1.0/24" {
			t.Errorf("Expected result[1] to be '10.5.1.0/24' (using network base address), got '%v'", resultArray[1])
		}
	})

	t.Run("CidrSubnetsWithIPv6OffsetOverflow", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrsubnets("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ff00/120", 0, 0)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for IPv6 offset overflow, got nil")
		}
		if !strings.Contains(err.Error(), "too large") {
			t.Errorf("Expected error message about offset being too large, got: %v", err)
		}
	})
}

func TestCidrNetmaskHelper(t *testing.T) {
	t.Run("CidrNetmaskWithValidInput", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrnetmask("10.5.0.0/16")}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "255.255.0.0" {
			t.Errorf("Expected result to be '255.255.0.0', got '%v'", result)
		}
	})

	t.Run("CidrNetmaskWithSlash24", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrnetmask("192.168.1.0/24")}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "255.255.255.0" {
			t.Errorf("Expected result to be '255.255.255.0', got '%v'", result)
		}
	})

	t.Run("CidrNetmaskWithSlash8", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		result, err := subject.Evaluate(`${cidrnetmask("10.0.0.0/8")}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if result != "255.0.0.0" {
			t.Errorf("Expected result to be '255.0.0.0', got '%v'", result)
		}
	})

	t.Run("CidrNetmaskWithInvalidArguments", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrnetmask("10.5.0.0/16", "extra")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid arguments, got nil")
		}
	})

	t.Run("CidrNetmaskWithNonStringPrefix", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrnetmask(42)}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for non-string prefix, got nil")
		}
	})

	t.Run("CidrNetmaskWithInvalidCIDR", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrnetmask("invalid")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for invalid CIDR, got nil")
		}
	})

	t.Run("CidrNetmaskWithIPv6", func(t *testing.T) {
		subject, _, _, _ := setupEvaluatorTest(t)

		_, err := subject.Evaluate(`${cidrnetmask("2001:db8::/32")}`, "", nil, false)

		if err == nil {
			t.Fatal("Expected error for IPv6 CIDR, got nil")
		}
		if !strings.Contains(err.Error(), "IPv4") {
			t.Errorf("Expected error to mention 'IPv4', got: %v", err)
		}
	})
}

func TestJsonStringNestedExpressions(t *testing.T) {
	newSubject := func() evaluator.ExpressionEvaluator {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"devices": []any{
					map[string]any{"id": "abc", "key": `${secret("vault", "item", "field-a")}`},
					map[string]any{"id": "def", "key": `${secret("vault", "item", "field-b")}`},
				},
				"pendingList": []any{map[string]any{"k": "${pending()}"}},
			}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")
		subject.Register("secret", func(params []any, deferred bool) (any, error) {
			return "value-of-" + params[2].(string), nil
		}, new(func(string, string, string) any))
		return subject
	}

	t.Run("ResolvesNestedSecretsInListBeforeMarshaling", func(t *testing.T) {
		subject := newSubject()

		result, err := subject.Evaluate(`${jsonString(devices)}`, "", nil, true)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		want := `[{"id":"abc","key":"value-of-field-a"},{"id":"def","key":"value-of-field-b"}]`
		if result != want {
			t.Errorf("Expected %s, got %v", want, result)
		}
	})

	t.Run("DefersWhenNestedExpressionCannotResolveYet", func(t *testing.T) {
		subject := newSubject()
		subject.Register("pending", func(params []any, deferred bool) (any, error) {
			if !deferred {
				return nil, &evaluator.DeferredError{}
			}
			return "ok", nil
		}, new(func() any))
		input := `${jsonString(pendingList)}`

		result, err := subject.Evaluate(input, "", nil, false)

		assertDeferredExpression(t, result, err, input)
	})
}

func TestToJSONNestedExpressions(t *testing.T) {
	newSubject := func() evaluator.ExpressionEvaluator {
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"devices": []any{
					map[string]any{"id": "abc", "key": `${secret("vault", "item", "field-a")}`},
					map[string]any{"id": "def", "key": `${secret("vault", "item", "field-b")}`},
				},
				"plain":       map[string]any{"b": 2, "a": "x"},
				"yamlMap":     map[any]any{"name": "x"},
				"pendingList": []any{map[string]any{"k": "${pending()}"}},
			}, nil
		}
		subject := evaluator.NewExpressionEvaluator(mockConfigHandler, "/project", "/template")
		subject.Register("secret", func(params []any, deferred bool) (any, error) {
			return "value-of-" + params[2].(string), nil
		}, new(func(string, string, string) any))
		return subject
	}

	t.Run("ResolvesNestedSecretsInListOfMapsBeforeMarshaling", func(t *testing.T) {
		subject := newSubject()

		result, err := subject.Evaluate(`${toJSON(devices)}`, "", nil, true)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		want := "[\n  {\n    \"id\": \"abc\",\n    \"key\": \"value-of-field-a\"\n  },\n  {\n    \"id\": \"def\",\n    \"key\": \"value-of-field-b\"\n  }\n]"
		if result != want {
			t.Errorf("Expected %s, got %v", want, result)
		}
	})

	t.Run("KeepsIndentedOutputForPlainValues", func(t *testing.T) {
		subject := newSubject()

		result, err := subject.Evaluate(`${toJSON(plain)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		want := "{\n  \"a\": \"x\",\n  \"b\": 2\n}"
		if result != want {
			t.Errorf("Expected %s, got %v", want, result)
		}
	})

	t.Run("MarshalsMapWithNonStringKeys", func(t *testing.T) {
		subject := newSubject()

		result, err := subject.Evaluate(`${toJSON(yamlMap)}`, "", nil, false)

		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		want := "{\n  \"name\": \"x\"\n}"
		if result != want {
			t.Errorf("Expected %s, got %v", want, result)
		}
	})

	t.Run("ReturnsErrorWhenMarshalFails", func(t *testing.T) {
		subject := newSubject()
		subject.(*evaluator.DefaultExpressionEvaluator).Shims.JsonMarshal = func(v any) ([]byte, error) {
			return nil, errors.New("marshal failed")
		}

		_, err := subject.Evaluate(`${toJSON(plain)}`, "", nil, false)

		if err == nil || !strings.Contains(err.Error(), "marshal failed") {
			t.Errorf("Expected marshal error, got: %v", err)
		}
	})

	t.Run("DefersWhenNestedExpressionCannotResolveYet", func(t *testing.T) {
		subject := newSubject()
		subject.Register("pending", func(params []any, deferred bool) (any, error) {
			if !deferred {
				return nil, &evaluator.DeferredError{}
			}
			return "ok", nil
		}, new(func() any))
		input := `${toJSON(pendingList)}`

		result, err := subject.Evaluate(input, "", nil, false)

		assertDeferredExpression(t, result, err, input)
	})

	t.Run("ReturnsErrorForWrongArgumentCount", func(t *testing.T) {
		subject := newSubject()

		_, err := subject.Evaluate(`${toJSON("a", "b")}`, "", nil, false)

		if err == nil {
			t.Error("Expected error for two arguments, got nil")
		}
	})
}
