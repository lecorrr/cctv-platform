// Package pki makes the certificates by which a centre and its sites know each other. Both sides trust the centre's own
// authority and nobody else, so no certificate that the world trusts opens this connection.
package pki

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"
)

const (
	// The clock of a site without internet may be behind. A new certificate has to be good there too.
	backdate      = 7 * 24 * time.Hour
	authorityLife = 20 * 365 * 24 * time.Hour
	// SiteLife is how long a site can be away and still come back on its own. It asks for the next certificate when half
	// of this is over.
	SiteLife = 365 * 24 * time.Hour
)

// Authority signs for one centre.
type Authority struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
}

func NewAuthority(name string) (*Authority, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	template := newTemplate(name, authorityLife)
	template.IsCA, template.BasicConstraintsValid, template.MaxPathLenZero = true, true, true
	template.KeyUsage = x509.KeyUsageCertSign
	cert, err := create(template, template, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("make the authority: %w", err)
	}
	return &Authority{cert, key}, nil
}

// OpenAuthority takes what Certificate and Key returned.
func OpenAuthority(certificate, key []byte) (*Authority, error) {
	cert, err := x509.ParseCertificate(certificate)
	if err != nil {
		return nil, fmt.Errorf("read the authority's certificate: %w", err)
	}
	if len(key) != ed25519.SeedSize {
		return nil, errors.New("read the authority's key: it has the wrong size")
	}
	private := ed25519.NewKeyFromSeed(key)
	if !private.Public().(ed25519.PublicKey).Equal(cert.PublicKey) {
		return nil, errors.New("the authority's key does not belong to its certificate")
	}
	return &Authority{cert, private}, nil
}

func (a *Authority) Certificate() []byte { return a.cert.Raw }

// Key is secret.
func (a *Authority) Key() []byte { return a.key.Seed() }

// ServerConfig makes a new certificate for the host under which the sites reach the centre. It lets in whoever has a
// certificate of this authority; who that is has to be asked for each connection.
func (a *Authority) ServerConfig(host string) (*tls.Config, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	// The key never leaves the memory, so the certificate lives as long as the process.
	template := newTemplate(host, authorityLife/2)
	template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	cert, err := create(template, a.cert, key.Public(), a.key)
	if err != nil {
		return nil, fmt.Errorf("make the server's certificate: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{cert.Raw}, PrivateKey: key}},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool(a.cert),
	}, nil
}

// Request is what a site sends to get a certificate for its key.
type Request struct{ request *x509.CertificateRequest }

func NewRequest(key ed25519.PrivateKey) ([]byte, error) {
	return x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "cctv-platform site"}}, key)
}

// ParseRequest refuses a request from somebody who does not have the key.
func ParseRequest(der []byte) (Request, error) {
	request, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return Request{}, fmt.Errorf("read the request for a certificate: %w", err)
	}
	if err := request.CheckSignature(); err != nil {
		return Request{}, fmt.Errorf("the request for a certificate is not signed with its own key: %w", err)
	}
	return Request{request}, nil
}

func (r Request) KeyHash() [32]byte { return sha256.Sum256(r.request.RawSubjectPublicKeyInfo) }

// SignSite makes the certificate. The name is for people to read; what counts is the key.
func (a *Authority) SignSite(r Request, name string) ([]byte, error) {
	template := newTemplate(name, SiteLife)
	template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	cert, err := create(template, a.cert, r.request.PublicKey, a.key)
	if err != nil {
		return nil, fmt.Errorf("sign the certificate: %w", err)
	}
	return cert.Raw, nil
}

// KeyHash names a site by the key that its certificate is for.
func KeyHash(cert *x509.Certificate) [32]byte { return sha256.Sum256(cert.RawSubjectPublicKeyInfo) }

// Fingerprint is for two people to compare over the telephone.
func Fingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x %x %x %x", sum[0:4], sum[4:8], sum[8:12], sum[12:16])
}

func NewSiteKey() (ed25519.PrivateKey, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	return key, err
}

// SiteConfig is the site's side of the connection. It refuses a certificate that the centre did not make for this key.
func SiteConfig(key ed25519.PrivateKey, certificate, authority []byte, host string) (*tls.Config, *x509.Certificate, error) {
	ca, err := x509.ParseCertificate(authority)
	if err != nil {
		return nil, nil, fmt.Errorf("read the authority's certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(certificate)
	if err != nil {
		return nil, nil, fmt.Errorf("read the site's certificate: %w", err)
	}
	if !key.Public().(ed25519.PublicKey).Equal(cert.PublicKey) {
		return nil, nil, errors.New("the certificate was made for another key: it answers a request that this site did not send last")
	}
	if err := cert.CheckSignatureFrom(ca); err != nil {
		return nil, nil, fmt.Errorf("the certificate is not from this authority: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		ServerName:   host,
		RootCAs:      pool(ca),
		Certificates: []tls.Certificate{{Certificate: [][]byte{certificate}, PrivateKey: key}},
	}, cert, nil
}

func pool(cert *x509.Certificate) *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(cert)
	return p
}

func newTemplate(name string, life time.Duration) *x509.Certificate {
	now := time.Now()
	return &x509.Certificate{
		Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-backdate), NotAfter: now.Add(life), KeyUsage: x509.KeyUsageDigitalSignature,
	}
}

func create(template, parent *x509.Certificate, public any, signer ed25519.PrivateKey) (*x509.Certificate, error) {
	var err error
	if template.SerialNumber, err = rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127)); err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, public, signer)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

const (
	Certificate        = "CERTIFICATE"
	CertificateRequest = "CERTIFICATE REQUEST"
)

func Encode(kind string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
}

func Decode(kind, text string) ([]byte, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil || block.Type != kind {
		return nil, fmt.Errorf("there is no %s in it", kind)
	}
	return block.Bytes, nil
}
