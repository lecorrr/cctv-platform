package onvif

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The answer in testdata is from wsdd, an independent implementation, to a question that this program asked.
const question = "uuid:0c7e7a4c-9d3a-4f0e-8f4b-5f6f0c6f0001"

func TestAnswersToASearch(t *testing.T) {
	data, err := os.ReadFile("testdata/probe_match.xml")
	require.NoError(t, err)
	answer := string(data)
	camera, ok := parseMatch(data, question)
	require.True(t, ok)
	assert.Equal(t, Found{
		ID: "urn:uuid:55a72ae9-1787-4e12-ab8b-4567327b23c6", Address: "http://192.0.2.2:1000/onvif/device_service", Name: "Acme Gate", Hardware: "H1",
	}, camera)

	const address = "http://192.0.2.2:1000/onvif/device_service"
	camera, ok = parseMatch([]byte(strings.Replace(answer, address, "http://[fe80::1]/onvif  http://192.0.2.7/onvif", 1)), question)
	require.True(t, ok)
	assert.Equal(t, "http://192.0.2.7/onvif", camera.Address)
	camera, ok = parseMatch([]byte(strings.Replace(answer, address, "http://[fd00::7]/onvif", 1)), question)
	require.True(t, ok)
	assert.Equal(t, "http://[fd00::7]/onvif", camera.Address, "a camera without IPv4")

	for name, other := range map[string]string{
		"an answer to somebody else": strings.Replace(answer, question, "uuid:another", 1),
		"no address":                 strings.Replace(answer, address, " ", 1),
		"half an answer":             answer[:len(answer)/2],
		"nothing":                    "",
	} {
		_, ok := parseMatch([]byte(other), question)
		assert.False(t, ok, name)
	}
}
