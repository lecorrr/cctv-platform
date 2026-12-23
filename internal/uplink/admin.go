package uplink

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"net"

	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/pki"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
)

// Request makes a new key for this site and returns what the centre has to sign. The key itself never leaves the site.
func Request(ctx context.Context, store *postgres.Store, key *sealed.Key) ([]byte, error) {
	private, err := pki.NewSiteKey()
	if err != nil {
		return nil, err
	}
	request, err := pki.NewRequest(private)
	if err != nil {
		return nil, fmt.Errorf("make the request: %w", err)
	}
	if err := store.RequestUplink(ctx, key.Seal(string(private), KeyOwner)); err != nil {
		return nil, err
	}
	return request, nil
}

// Join takes the centre's answer to the last request.
func Join(ctx context.Context, store *postgres.Store, key *sealed.Key, actor string, answer exchange.Invitation) error {
	if err := answer.Check(); err != nil {
		return err
	}
	private, err := store.RequestedKey(ctx)
	if err != nil {
		return err
	}
	opened, err := key.Open(private, KeyOwner)
	if err != nil {
		return fmt.Errorf("open the key of the request: %w", err)
	}
	host, _, err := net.SplitHostPort(answer.Centre)
	if err != nil {
		return err
	}
	if _, _, err := pki.SiteConfig(ed25519.PrivateKey(opened), answer.Certificate, answer.Authority, host); err != nil {
		return err
	}
	return store.JoinCentre(ctx, actor, postgres.Uplink{
		SiteID: answer.SiteID, SiteName: answer.Site, Address: answer.Centre,
		Authority: answer.Authority, Certificate: answer.Certificate, PrivateKey: private,
	})
}
