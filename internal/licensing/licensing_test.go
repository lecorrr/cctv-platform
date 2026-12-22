//go:build integration

package licensing_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/licensing"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

func TestTheKeeper(t *testing.T) {
	db := testenv.StartPostgres(t)
	owner, err := postgres.Open(t.Context(), db.OwnerURL(), "test")
	require.NoError(t, err)
	t.Cleanup(owner.Close)
	key, err := licence.NewSigningKey("test")
	require.NoError(t, err)
	vendor, err := licence.ParseKeys(key.Public())
	require.NoError(t, err)

	api := db.Store("cctv_api")
	keeper := licensing.NewKeeper(api, vendor, testenv.Logger(t))
	_, err = keeper.Current(t.Context())
	require.Error(t, err, "it is not set up")

	require.NoError(t, owner.EnsureInstallation(t.Context(), "setup"))
	view, err := keeper.Current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, licence.Trial, view.State)

	terms, err := licence.NewTerms(view.Installation, "Bridge", time.Now(), time.Now().AddDate(0, 1, 0), 5, nil)
	require.NoError(t, err)
	text, err := terms.Sign(key)
	require.NoError(t, err)
	require.NoError(t, owner.InstallLicence(t.Context(), "admin", terms, text))
	view, err = licensing.Read(t.Context(), api, vendor)
	require.NoError(t, err)
	assert.Equal(t, licence.Valid, view.State)
	assert.Equal(t, 5, view.Cameras())
	view, err = licensing.Read(t.Context(), api, nil)
	require.NoError(t, err)
	assert.Equal(t, licence.Trial, view.State, "a build that does not know the vendor")
	assert.Contains(t, view.Problem, "vendor's key")

	api.Close()
	view, err = keeper.Current(t.Context())
	require.NoError(t, err, "the last view stays while the database is away")
	assert.Equal(t, licence.Trial, view.State)
}
