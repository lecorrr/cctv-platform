package pki_test

import (
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/pki"
)

type site struct {
	key  ed25519.PrivateKey
	cert []byte
	hash [32]byte
}

func newAuthority(t *testing.T) *pki.Authority {
	t.Helper()
	a, err := pki.NewAuthority("centre")
	require.NoError(t, err)
	return a
}

func join(t *testing.T, a *pki.Authority) site {
	t.Helper()
	key, err := pki.NewSiteKey()
	require.NoError(t, err)
	der, err := pki.NewRequest(key)
	require.NoError(t, err)
	request, err := pki.ParseRequest(der)
	require.NoError(t, err)
	cert, err := a.SignSite(request, "Kyiv")
	require.NoError(t, err)
	return site{key, cert, request.KeyHash()}
}

// shake lets the two shake hands and returns what each of them thinks of it.
func shake(t *testing.T, server, client *tls.Config) (seen *x509.Certificate, serverErr, clientErr error) {
	t.Helper()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", server)
	require.NoError(t, err)
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		if _, err = conn.Write([]byte("hello")); err == nil {
			seen = conn.(*tls.Conn).ConnectionState().PeerCertificates[0]
		}
		done <- err
	}()
	dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: client}
	conn, clientErr := dialer.DialContext(t.Context(), "tcp", listener.Addr().String())
	if clientErr == nil {
		_, clientErr = conn.Read(make([]byte, 5)) // in TLS 1.3 the client hears only now that it was refused
		conn.Close()
	}
	return seen, <-done, clientErr
}

func TestACentreAndItsSite(t *testing.T) {
	a := newAuthority(t)
	kyiv := join(t, a)
	for _, host := range []string{"centre.example", "192.0.2.1", "2001:db8::1"} {
		server, err := a.ServerConfig(host)
		require.NoError(t, err)
		client, cert, err := pki.SiteConfig(kyiv.key, kyiv.cert, a.Certificate(), host)
		require.NoError(t, err)
		seen, serverErr, clientErr := shake(t, server, client)
		require.NoError(t, serverErr)
		require.NoError(t, clientErr)
		assert.Equal(t, kyiv.hash, pki.KeyHash(seen))
		assert.WithinDuration(t, time.Now().Add(pki.SiteLife), cert.NotAfter, time.Minute)
		assert.True(t, cert.NotBefore.Before(time.Now().AddDate(0, 0, -6)), "a clock that is some days behind does not matter")
	}
}

func TestStrangersAreRefused(t *testing.T) {
	a, other := newAuthority(t), newAuthority(t)
	kyiv, stranger := join(t, a), join(t, other)
	server, err := a.ServerConfig("centre.example")
	require.NoError(t, err)
	connect := func(s site, authority *pki.Authority, host string) *tls.Config {
		config, _, err := pki.SiteConfig(s.key, s.cert, authority.Certificate(), host)
		require.NoError(t, err)
		return config
	}

	good := connect(kyiv, a, "centre.example")
	anonymous := good.Clone()
	anonymous.Certificates = nil
	_, serverErr, _ := shake(t, server, anonymous)
	require.Error(t, serverErr, "no certificate")
	foreign := connect(stranger, other, "centre.example")
	foreign.RootCAs = good.RootCAs
	_, serverErr, _ = shake(t, server, foreign)
	require.Error(t, serverErr, "a certificate of another authority")
	_, _, clientErr := shake(t, server, connect(stranger, other, "centre.example"))
	require.Error(t, clientErr, "a centre of another authority")
	_, _, clientErr = shake(t, server, connect(kyiv, a, "another.example"))
	require.Error(t, clientErr, "a server under another name")

	// A site must not be able to pass for the centre.
	impostor := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: good.Certificates, ClientAuth: tls.RequireAnyClientCert}
	hopeful := good.Clone()
	hopeful.ServerName = "Kyiv"
	_, _, clientErr = shake(t, impostor, hopeful)
	require.Error(t, clientErr)
	// And the centre's certificate does not open the centre as if it were a site.
	_, serverErr, _ = shake(t, server, &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: good.RootCAs, ServerName: "centre.example", Certificates: server.Certificates})
	require.Error(t, serverErr)
	old := good.Clone()
	old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	_, serverErr, _ = shake(t, server, old)
	require.Error(t, serverErr, "an old version of TLS")
}

func TestWhatDoesNotFit(t *testing.T) {
	a, other := newAuthority(t), newAuthority(t)
	kyiv, lviv := join(t, a), join(t, a)
	_, _, err := pki.SiteConfig(lviv.key, kyiv.cert, a.Certificate(), "x")
	require.ErrorContains(t, err, "another key")
	_, _, err = pki.SiteConfig(kyiv.key, kyiv.cert, other.Certificate(), "x")
	require.ErrorContains(t, err, "not from this authority")

	request, err := pki.NewRequest(kyiv.key)
	require.NoError(t, err)
	request[len(request)-1] ^= 1
	_, err = pki.ParseRequest(request)
	require.ErrorContains(t, err, "not signed with its own key")
	_, err = pki.ParseRequest([]byte("x"))
	require.Error(t, err)

	again, err := pki.OpenAuthority(a.Certificate(), a.Key())
	require.NoError(t, err)
	assert.Equal(t, a.Certificate(), again.Certificate())
	_, err = pki.OpenAuthority(a.Certificate(), other.Key())
	require.ErrorContains(t, err, "does not belong")
	_, err = pki.OpenAuthority(a.Certificate(), []byte("short"))
	require.Error(t, err)

	text := pki.Encode(pki.Certificate, kyiv.cert)
	der, err := pki.Decode(pki.Certificate, "From: the centre\n\n"+text)
	require.NoError(t, err)
	assert.Equal(t, kyiv.cert, der)
	_, err = pki.Decode(pki.CertificateRequest, text)
	require.Error(t, err)
}
