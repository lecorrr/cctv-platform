package operator

import (
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/detection"
)

func contract(t *testing.T) *openapi3.T {
	t.Helper()
	spec, err := openapi3.NewLoader().LoadFromFile("../../api/openapi/operator.yaml")
	require.NoError(t, err)
	return spec
}

func TestEveryOperationHasARule(t *testing.T) {
	spec := contract(t)
	rules := 0
	for path, item := range spec.Paths.Map() {
		for method, operation := range item.Operations() {
			name := strings.ToUpper(operation.OperationID[:1]) + operation.OperationID[1:]
			_, ruled := permissions[name]
			assert.True(t, ruled || openOperations[name] || name == "CreateSession", "%s %s (%s) has no access rule", method, path, name)
			rules++
		}
	}
	assert.Equal(t, len(permissions)+len(openOperations)+1, rules, "a rule is left over from a removed operation")
}

func TestTheContractsAgreeOnClassesAndColours(t *testing.T) {
	spec := contract(t)
	for schema, want := range map[string][]string{"VehicleClass": detection.VehicleClasses(), "Colour": detection.Colours()} {
		var got []string
		for _, value := range spec.Components.Schemas[schema].Value.Enum {
			got = append(got, value.(string))
		}
		assert.Equal(t, want, got, schema)
	}
}

func TestPasswordRules(t *testing.T) {
	for _, weak := range []string{"", "short", "fourteen chars", "my name is olena indeed"} {
		_, err := HashPassword("olena", weak)
		require.Error(t, err, "%q", weak)
	}
	_, err := HashPassword("olena", "correct horse battery")
	assert.NoError(t, err)
}
