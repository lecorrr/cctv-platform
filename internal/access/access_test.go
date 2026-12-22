package access_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lecorrr/cctv-platform/internal/access"
)

func TestDutiesAreSeparate(t *testing.T) {
	for _, role := range access.Roles() {
		if role == access.Auditor {
			assert.Equal(t, []access.Permission{access.ReadAudit}, role.Permissions())
			continue
		}
		assert.False(t, role.Can(access.ReadAudit), "%s must not read the audit log", role)
	}
	assert.False(t, access.Operator.Can(access.RunSearches))
	assert.False(t, access.Analyst.Can(access.EditWatchlist))
}

func TestUnknownRoleMayDoNothing(t *testing.T) {
	assert.False(t, access.Role("root").Valid())
	assert.Empty(t, access.Role("root").Permissions())
	assert.False(t, access.Role("").Can(access.ReadCameras))
}
