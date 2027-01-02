package terraform_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBackendLocationChanged(t *testing.T) {
	const tfvars = "/project/contexts/prod/backend.tfvars"
	for _, tc := range []struct {
		name        string
		backendType string
		config      string
		tfvars      string
		initArgs    []string
		changed     bool
	}{
		{"SameLocation", "s3", `{"bucket":"b","key":"k","region":null,"profile":"old"}`, "", []string{"-backend=true", "-backend-config=bucket=b", "-backend-config=key=k", "-backend-config=profile=new"}, false},
		{"OnlyTheArgsSetAField", "s3", `{"bucket":"b","region":null}`, "", []string{"-backend-config=bucket=b", "-backend-config=region=us-west-2"}, true},
		{"OnlyThePointerSetsAField", "s3", `{"bucket":"b","workspace_key_prefix":"ws"}`, "", []string{"-backend-config=bucket=b"}, true},
		{"EmptyEqualsUnset", "s3", `{"bucket":"b","region":""}`, "", []string{"-backend-config=bucket=b"}, false},
		{"KeysThatCleanToTheSamePathDiffer", "s3", `{"key":"a//b"}`, "", []string{"-backend-config=key=a/b"}, true},
		{"FileSetsTheSameBucket", "s3", `{"bucket":"b","key":"k"}`, `bucket = "b"`, []string{"-backend-config=" + tfvars, "-backend-config=key=k"}, false},
		{"FileSetsAnotherBucket", "s3", `{"bucket":"old","key":"k"}`, `bucket = "new"`, []string{"-backend-config=" + tfvars, "-backend-config=key=k"}, true},
		{"LastArgWinsOverTheFile", "s3", `{"bucket":"b"}`, `bucket = "other"`, []string{"-backend-config=" + tfvars, "-backend-config=bucket=b"}, false},
		{"FileSetsTheSameEndpoints", "s3", `{"bucket":"b","endpoints":{"s3":"https://a","sso":null}}`, "bucket = \"b\"\nendpoints = { s3 = \"https://a\" }", []string{"-backend-config=" + tfvars}, false},
		{"FileSetsOtherEndpoints", "s3", `{"bucket":"b","endpoints":{"s3":"https://a"}}`, "bucket = \"b\"\nendpoints = { s3 = \"https://b\" }", []string{"-backend-config=" + tfvars}, true},
		{"EndpointsOfNullsEqualUnset", "s3", `{"bucket":"b","endpoints":{"s3":null}}`, "", []string{"-backend-config=bucket=b"}, false},
		{"FileIsMissing", "s3", `{"bucket":"b"}`, "", []string{"-backend-config=" + tfvars, "-backend-config=bucket=b"}, true},
		{"FileDoesNotParse", "s3", `{"bucket":"b"}`, `bucket = `, []string{"-backend-config=" + tfvars, "-backend-config=bucket=b"}, true},
		{"FileHasABlockAndTheSameLocation", "kubernetes", `{"secret_suffix":"cni","exec":[{"command":"aws"}]}`, "exec {\n  command = \"aws\"\n}", []string{"-backend-config=" + tfvars, "-backend-config=secret_suffix=cni"}, false},
		{"FileHasABlockAndAnotherLocation", "kubernetes", `{"namespace":"old","secret_suffix":"cni"}`, "namespace = \"new\"\nexec {\n  command = \"aws\"\n}", []string{"-backend-config=" + tfvars, "-backend-config=secret_suffix=cni"}, true},
		{"ArgSetsTheSameEndpoints", "s3", `{"bucket":"b","endpoints":{"s3":"https://a","sso":null}}`, "", []string{"-backend-config=bucket=b", `-backend-config=endpoints={ s3 = "https://a" }`}, false},
		{"ArgSetsOtherEndpoints", "s3", `{"bucket":"b","endpoints":{"s3":"https://a"}}`, "", []string{"-backend-config=bucket=b", `-backend-config=endpoints={ s3 = "https://b" }`}, true},
		{"ArgEndpointsDoNotParse", "s3", `{"bucket":"b"}`, "", []string{"-backend-config=bucket=b", "-backend-config=endpoints={"}, true},
		{"ArgEndpointsHaveAReference", "s3", `{"bucket":"b"}`, "", []string{"-backend-config=bucket=b", "-backend-config=endpoints=var.e"}, true},
		{"FileHasAReference", "s3", `{"bucket":"b"}`, `bucket = var.b`, []string{"-backend-config=" + tfvars}, true},
		{"UnsetNamespaceIsDefault", "kubernetes", `{"namespace":null,"secret_suffix":"cni"}`, "", []string{"-backend-config=secret_suffix=cni", "-backend-config=namespace=default"}, false},
		{"NamespaceDiffers", "kubernetes", `{"namespace":"old","secret_suffix":"cni"}`, "", []string{"-backend-config=secret_suffix=cni"}, true},
		{"ContainerDiffers", "azurerm", `{"container_name":"old"}`, "", []string{"-backend-config=container_name=new"}, true},
		{"PrefixDiffers", "gcs", `{"bucket":"b","prefix":"old"}`, "", []string{"-backend-config=bucket=b", "-backend-config=prefix=new"}, true},
		{"LocalPathDiffers", "local", `{"path":"/old"}`, "", []string{"-backend-config=path=/new"}, true},
		{"UnknownBackendType", "http", `{"address":"old"}`, "", []string{"-backend-config=address=new"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a backend pointer, and a backend.tfvars when the case has one
			readFile := func(path string) ([]byte, error) {
				switch {
				case path == filepath.Join("/data", "terraform.tfstate"):
					return []byte(`{"backend":{"type":"` + tc.backendType + `","config":` + tc.config + `}}`), nil
				case path == tfvars && tc.tfvars != "":
					return []byte(tc.tfvars), nil
				}
				return nil, os.ErrNotExist
			}

			// When the args are compared with the pointer
			got := terraform.BackendLocationChanged(readFile, "/data", tc.backendType, tc.initArgs)

			// Then only another state location is a change
			if got != tc.changed {
				t.Errorf("Expected %v, got %v", tc.changed, got)
			}
		})
	}

	for name, pointer := range map[string]string{
		"NoPointer":           "",
		"InvalidPointer":      "{",
		"AnotherBackendType":  `{"backend":{"type":"local","config":{"path":"/old"}}}`,
		"PointerWithNoConfig": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			// Given a pointer that says nothing about an s3 location
			readFile := func(string) ([]byte, error) {
				if pointer == "" {
					return nil, os.ErrNotExist
				}
				return []byte(pointer), nil
			}

			// When the args are compared with the pointer
			// Then there is no change
			if terraform.BackendLocationChanged(readFile, "/data", "s3", []string{"-backend-config=bucket=b"}) {
				t.Error("Expected no change")
			}
		})
	}
}
