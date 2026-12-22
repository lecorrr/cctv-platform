package operator

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/access"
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

func TestAnOperationWithoutARuleIsClosed(t *testing.T) {
	for _, role := range access.Roles() {
		assert.False(t, allowed(role, "DeleteEverything"), role)
	}
}

func TestClientIP(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}
	for name, tc := range map[string]struct {
		peer    string
		headers []string
		want    string
	}{
		"direct":                          {"192.0.2.7:4000", nil, "192.0.2.7"},
		"a client that claims an address": {"192.0.2.7:4000", []string{"198.51.100.1"}, "192.0.2.7"},
		"behind a proxy":                  {"10.0.0.5:4000", []string{"192.0.2.7"}, "192.0.2.7"},
		"a claim passed on by the proxy":  {"10.0.0.5:4000", []string{"198.51.100.1, 192.0.2.7"}, "192.0.2.7"},
		"a claim in a header of its own":  {"10.0.0.5:4000", []string{"198.51.100.1", "192.0.2.7"}, "192.0.2.7"},
		"two proxies":                     {"10.0.0.5:4000", []string{"192.0.2.7, 10.0.0.6"}, "192.0.2.7"},
		"nonsense from the client":        {"10.0.0.5:4000", []string{"<script>, 192.0.2.7"}, "192.0.2.7"},
		"a proxy without the header":      {"10.0.0.5:4000", nil, "10.0.0.5"},
		"IPv6":                            {"[::ffff:10.0.0.5]:4000", []string{"2001:db8::7"}, "2001:db8::7"},
	} {
		t.Run(name, func(t *testing.T) {
			r := &http.Request{RemoteAddr: tc.peer, Header: http.Header{"X-Forwarded-For": tc.headers}}
			assert.Equal(t, tc.want, clientIP(r, proxies))
		})
	}
}
