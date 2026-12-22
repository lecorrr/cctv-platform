//go:build integration

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// licensor runs the vendor's program where its key is.
func licensor(t *testing.T, p *platform, stdin string, args ...string) (string, error) {
	t.Helper()
	folder := t.TempDir()
	secret, err := p.vendor.PEM()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(folder, "licence.key"), secret, 0o600))
	cmd := exec.Command(filepath.Join(p.bin, "licensor"), args...)
	cmd.Dir, cmd.Stdin = folder, strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestALicenceComesFromTheVendor(t *testing.T) {
	p := build(t)
	p.ctl("", "setup")
	assert.Contains(t, p.ctl("", "licence", "show"), "trial, 0 of 16 cameras")
	p.addDevice("north 1=north", "north 2=north")
	request := p.ctl("", "licence", "request")

	out, err := licensor(t, p, request, "issue", "-customer", "Bridge", "-cameras", "1", "-until", "2099-12-31")
	require.Error(t, err)
	assert.Contains(t, out, "for 1 cameras and there are 2", "the vendor hears of it before the customer does")
	signed, err := licensor(t, p, request, "issue", "-customer", "Bridge", "-cameras", "3", "-until", "2099-12-31", "-features", "video")
	require.NoError(t, err, signed)

	out, err = p.tryCtl(strings.Replace(signed, `"cameras": 3`, `"cameras": 300`, 1), "licence", "install")
	require.Error(t, err)
	assert.Contains(t, out, "the signature does not fit the text")
	assert.Contains(t, p.ctl(signed, "licence", "install"), "installed: Bridge, 3 cameras, until 2099-12-31, features: video")
	assert.Contains(t, p.ctl("", "licence", "show"), "valid, 2 of 3 cameras, Bridge until 2099-12-31")

	out, err = p.tryCtl("", "device", "add", "-name", "second", "-camera", "a=north", "-camera", "b=north")
	require.Error(t, err)
	assert.Contains(t, out, "it would be 4, and the limit is 3")
	p.ctl("", "device", "add", "-name", "second", "-camera", "a=north")

	// The same file at another customer's.
	other := build(t)
	other.vendor = p.vendor
	other.bin = p.bin
	other.ctl("", "setup")
	out, err = other.tryCtl(signed, "licence", "install")
	require.Error(t, err)
	assert.Contains(t, out, "made out to another installation")
}
