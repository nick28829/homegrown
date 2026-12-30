// Package pki is the garden's own certificate authority. Servers use its
// certificates to recognise each other.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// serverName is in every certificate, because servers are found by
	// address and not by name.
	serverName = "node.homegrown.internal"
	nodePrefix = "node-"
	day        = 24 * time.Hour
	validity   = 20 * 365 * day // of the garden's own certificate
	// serverValidity is long, because servers renew after a third of it, and
	// one that was off for longer than the rest has to join again.
	serverValidity = 2 * 365 * day
)

type CA struct {
	Cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func NewCA() (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	t := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "Homegrown garden"},
		NotBefore:             time.Now().Add(-24 * time.Hour), // clocks differ
		NotAfter:              time.Now().Add(validity),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, key.Public(), key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return &CA{cert, key}, err
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127)) // never fails
	return n
}

// KeyPEM returns the private key for storage.
func (ca *CA) KeyPEM() ([]byte, error) { return keyPEM(ca.key) }

func ParseCA(cert, key []byte) (*CA, error) {
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, err
	}
	k, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || !pair.Leaf.IsCA {
		return nil, errors.New("not a certificate authority")
	}
	return &CA{pair.Leaf, k}, nil
}

// NewKey creates the key of a server and the request for its certificate.
func NewKey() (key, csr []byte, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	if key, err = keyPEM(k); err != nil {
		return nil, nil, err
	}
	csr, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, k)
	return key, csr, err
}

// Sign issues the certificate of a server. Nothing but the key is taken from
// the request.
func (ca *CA) Sign(csr []byte, id int, address netip.Addr) ([]byte, error) {
	r, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		return nil, err
	}
	if err := r.CheckSignature(); err != nil {
		return nil, err
	}
	end := time.Now().Add(serverValidity)
	if end.After(ca.Cert.NotAfter) {
		end = ca.Cert.NotAfter
	}
	t := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: nodePrefix + strconv.Itoa(id)},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     end,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:     []string{serverName},
		IPAddresses:  []net.IP{address.AsSlice()},
	}
	der, err := x509.CreateCertificate(rand.Reader, t, ca.Cert, r.PublicKey, ca.key)
	return CertPEM(der), err
}

func CertPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func keyPEM(k *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), err
}

// Fingerprint identifies a certificate.
func Fingerprint(c *x509.Certificate) string {
	h := sha256.Sum256(c.Raw)
	return hex.EncodeToString(h[:])
}

// NodeID returns which server a verified certificate belongs to.
func NodeID(c *x509.Certificate) (int, error) {
	s, ok := strings.CutPrefix(c.Subject.CommonName, nodePrefix)
	id, err := strconv.Atoi(s)
	if !ok || err != nil {
		return 0, fmt.Errorf("%q is not a server", c.Subject.CommonName)
	}
	return id, nil
}

// Identity is a server's certificate together with the garden's.
type Identity struct {
	Root *x509.Certificate
	pair atomic.Pointer[tls.Certificate]
}

// Leaf is the server's certificate.
func (i *Identity) Leaf() *x509.Certificate { return i.pair.Load().Leaf }

// Replace continues with another certificate for new connections.
func (i *Identity) Replace(next *Identity) { i.pair.Store(next.pair.Load()) }

// RenewAt says when the server should ask for a new certificate.
func (i *Identity) RenewAt() time.Time {
	c := i.Leaf()
	third := c.NotAfter.Sub(c.NotBefore) / 3
	return c.NotBefore.Add(min(third, serverValidity/3)) // the first ones lasted for 20 years
}

func ParseIdentity(root, cert, key []byte) (*Identity, error) {
	b, _ := pem.Decode(root)
	if b == nil {
		return nil, errors.New("damaged certificate")
	}
	r, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, err
	}
	// Joining servers check the root against their token, so send it too.
	pair.Certificate = append(pair.Certificate, r.Raw)
	i := &Identity{Root: r}
	i.pair.Store(&pair)
	return i, nil
}

func (i *Identity) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(i.Root)
	return p
}

// Server accepts servers of the garden, and callers without a certificate,
// which may only join.
func (i *Identity) Server() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return i.pair.Load(), nil },
		ClientAuth:     tls.VerifyClientCertIfGiven,
		ClientCAs:      i.pool(),
	}
}

// Client only talks to servers of the garden.
func (i *Identity) Client() *tls.Config {
	return &tls.Config{
		MinVersion:           tls.VersionTLS13,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return i.pair.Load(), nil },
		RootCAs:              i.pool(),
		ServerName:           serverName,
	}
}

// Stranger only talks to servers of the garden, but does not say who it is.
// Gateways use it to pass on requests from the internet, which must not get
// the rights of a server.
func (i *Identity) Stranger() *tls.Config {
	c := i.Client()
	c.GetClientCertificate = nil
	return c
}

// JoinClient only talks to the garden with this fingerprint. root receives
// the garden's certificate.
func JoinClient(fingerprint string, root *[]byte) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The usual check needs a known root. VerifyConnection replaces it.
		InsecureSkipVerify: true, //nolint:gosec
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) < 2 {
				return errors.New("this server does not belong to a garden")
			}
			r := s.PeerCertificates[len(s.PeerCertificates)-1]
			if Fingerprint(r) != fingerprint {
				return errors.New("this server belongs to another garden than the token")
			}
			pool := x509.NewCertPool()
			pool.AddCert(r)
			_, err := s.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: pool, DNSName: serverName})
			if err == nil {
				*root = CertPEM(r.Raw)
			}
			return err
		},
	}
}
