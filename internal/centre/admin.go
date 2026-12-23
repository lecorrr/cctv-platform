package centre

import (
	"context"

	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/pki"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
)

// Make turns this installation into a centre, with an authority of its own.
func Make(ctx context.Context, store *postgres.Store, key *sealed.Key, actor, address string) error {
	if err := exchange.CheckAddress(address); err != nil {
		return err
	}
	authority, err := pki.NewAuthority("cctv-platform centre " + address)
	if err != nil {
		return err
	}
	return store.MakeCentre(ctx, actor, postgres.Centre{
		Address: address, Certificate: authority.Certificate(), PrivateKey: key.Seal(string(authority.Key()), KeyOwner),
	})
}

// AddSite answers the request of a site.
func AddSite(ctx context.Context, store *postgres.Store, key *sealed.Key, actor, name string, request pki.Request) (exchange.Invitation, error) {
	made, err := store.Centre(ctx)
	if err != nil {
		return exchange.Invitation{}, err
	}
	authority, err := openAuthority(made, key)
	if err != nil {
		return exchange.Invitation{}, err
	}
	certificate, err := authority.SignSite(request, name)
	if err != nil {
		return exchange.Invitation{}, err
	}
	id, err := store.AddSite(ctx, actor, name, request.KeyHash())
	if err != nil {
		return exchange.Invitation{}, err
	}
	return exchange.Invitation{SiteID: id, Site: name, Centre: made.Address, Authority: made.Certificate, Certificate: certificate}, nil
}
