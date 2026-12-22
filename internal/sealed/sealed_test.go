package sealed_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/sealed"
)

func TestSealedTextOpensOnlyForItsOwner(t *testing.T) {
	secret := strings.Repeat("0123456789", 4)
	key, err := sealed.NewKey(secret, "cameras")
	require.NoError(t, err)
	const address = "rtsp://admin:pass@192.0.2.10/stream"
	first, second := key.Seal(address, "camera 1"), key.Seal(address, "camera 1")
	assert.NotContains(t, string(first), "pass")
	assert.NotEqual(t, first, second, "equal passwords must not look equal")

	got, err := key.Open(first, "camera 1")
	require.NoError(t, err)
	assert.Equal(t, address, got)

	_, err = key.Open(first, "camera 2")
	require.ErrorIs(t, err, sealed.ErrOpen, "moved to another camera")
	first[len(first)-1] ^= 1
	_, err = key.Open(first, "camera 1")
	require.ErrorIs(t, err, sealed.ErrOpen, "changed")
	_, err = key.Open(nil, "camera 1")
	require.ErrorIs(t, err, sealed.ErrOpen, "empty")

	for name, other := range map[string][2]string{"another secret": {secret + "x", "cameras"}, "another purpose": {secret, "backups"}} {
		key, err := sealed.NewKey(other[0], other[1])
		require.NoError(t, err)
		_, err = key.Open(second, "camera 1")
		require.ErrorIs(t, err, sealed.ErrOpen, name)
	}
	_, err = sealed.NewKey("short", "cameras")
	require.Error(t, err)
}
