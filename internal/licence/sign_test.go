package licence_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"testing"

	"github.com/lecorrr/cctv-platform/internal/licence"
)

// signText signs whatever a future vendor might write.
func signText(t *testing.T, key licence.SigningKey, body string) string {
	t.Helper()
	signature := ed25519.Sign(key.Private, []byte("cctv-platform licence\n"+body))
	return fmt.Sprintf("%s--- signed with %s ---\n%s\n", body, key.ID, base64.StdEncoding.EncodeToString(signature))
}
