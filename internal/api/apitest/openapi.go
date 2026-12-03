package apitest

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const openAPIPath = "../../openapi.yaml"

// VehicleIDSchemaRef is the one schema every vehicle-id-shaped field in the
// spec must reference. It doubles as a location, because Mappings() files that
// schema under the same string — see TestOpenAPI_VehicleIDSchemaIsSingleSource.
const VehicleIDSchemaRef = "#/components/schemas/VehicleID"

// OpenAPISpec is openapi.yaml as the tests read it.
type OpenAPISpec struct {
	Paths map[string]map[string]any `yaml:"paths"`

	// Document is the same file decoded without a schema. The typed view above
	// reads better for the route checks; the untyped one lets the $ref and
	// vehicle-id walks visit every node without knowing its shape.
	Document map[string]any
}

// LoadOpenAPISpec reads and decodes openapi.yaml from the repository root.
func LoadOpenAPISpec(t *testing.T) *OpenAPISpec {
	t.Helper()

	data, err := os.ReadFile(openAPIPath)
	require.NoError(t, err, "openapi.yaml must exist at the repo root")

	var spec OpenAPISpec
	require.NoError(t, yaml.Unmarshal(data, &spec), "openapi.yaml must parse as valid YAML")
	require.NoError(t, yaml.Unmarshal(data, &spec.Document))
	require.NotEmpty(t, spec.Paths, "openapi.yaml must document at least one path")
	return &spec
}

// Operation is the spec's operation for method on path, if it has one.
func (s *OpenAPISpec) Operation(path, method string) (map[string]any, bool) {
	pathItem, ok := s.Paths[path]
	if !ok {
		return nil, false
	}
	operation, ok := pathItem[strings.ToLower(method)].(map[string]any)
	return operation, ok
}

// Mappings returns every mapping in the document keyed by its location, using
// the same "#/components/schemas/Name" syntax that $ref uses. That shared
// spelling is what lets TestOpenAPI_AllRefsResolve look a reference up
// directly.
func (s *OpenAPISpec) Mappings() map[string]map[string]any {
	found := make(map[string]map[string]any)

	var walk func(location string, node any)
	walk = func(location string, node any) {
		switch typed := node.(type) {
		case map[string]any:
			found[location] = typed
			for key, child := range typed {
				walk(location+"/"+key, child)
			}
		case []any:
			for i, child := range typed {
				walk(location+"/"+strconv.Itoa(i), child)
			}
		}
	}
	walk("#", s.Document)

	return found
}
