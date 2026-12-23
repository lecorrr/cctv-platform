package exchange

import (
	"errors"
	"fmt"
	"net"
	"strconv"

	"github.com/google/uuid"
)

// Invitation is the centre's answer to a site that wants to join. It holds nothing secret. Whoever changed it on the way
// could bring the site to another centre, so people compare the fingerprint of the authority.
type Invitation struct {
	SiteID uuid.UUID `json:"site_id"`
	Site   string    `json:"site"`
	// HOST:PORT
	Centre string `json:"centre"`
	// Both in DER.
	Authority   []byte `json:"authority"`
	Certificate []byte `json:"certificate"`
}

func (i Invitation) Check() error {
	if i.SiteID == uuid.Nil || i.Site == "" {
		return errors.New("it names no site")
	}
	return CheckAddress(i.Centre)
}

// CheckAddress takes the address under which the sites reach their centre.
func CheckAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("the address of the centre has to be HOST:PORT: %w", err)
	}
	if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 || host == "" {
		return fmt.Errorf("the address of the centre has to be HOST:PORT, not %q", address)
	}
	return nil
}
