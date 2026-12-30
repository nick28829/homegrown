package pki

import (
	"crypto/tls"
	"net"
	"net/netip"
	"testing"
	"time"
)

func identity(t *testing.T, ca *CA, id int) *Identity {
	t.Helper()
	key, csr, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.Sign(csr, id, netip.MustParseAddr("10.90.1.1"))
	if err != nil {
		t.Fatal(err)
	}
	i, err := ParseIdentity(CertPEM(ca.Cert.Raw), cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func handshake(server, client *tls.Config) (tls.ConnectionState, error) {
	a, b := net.Pipe()
	defer func() { _ = a.Close(); _ = b.Close() }()
	s := tls.Server(a, server)
	done := make(chan error, 1)
	go func() { done <- s.Handshake(); _, _ = s.Read(make([]byte, 1)) }()
	c := tls.Client(b, client)
	if err := c.Handshake(); err != nil {
		return tls.ConnectionState{}, err
	}
	// The server may still send a rejection, which needs a reader.
	go func() { _, _ = c.Read(make([]byte, 1)) }()
	err := <-done
	return s.ConnectionState(), err
}

func TestIdentity(t *testing.T) {
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	server, client, stranger := identity(t, ca, 1), identity(t, ca, 7), identity(t, other, 7)

	s, err := handshake(server.Server(), client.Client())
	if err != nil {
		t.Fatal(err)
	}
	if id, err := NodeID(s.PeerCertificates[0]); err != nil || id != 7 {
		t.Errorf("client is %d, %v", id, err)
	}
	if _, err := handshake(stranger.Server(), client.Client()); err == nil {
		t.Error("the client accepted a server of another garden")
	}
	c := stranger.Client()
	c.RootCAs = server.pool()
	if _, err := handshake(server.Server(), c); err == nil {
		t.Error("the server accepted a client of another garden")
	}

	var root []byte
	if _, err := handshake(server.Server(), JoinClient(Fingerprint(ca.Cert), &root)); err != nil || string(root) != string(CertPEM(ca.Cert.Raw)) {
		t.Errorf("join: %v", err)
	}
	if _, err := handshake(stranger.Server(), JoinClient(Fingerprint(ca.Cert), &root)); err == nil {
		t.Error("the token was accepted for another garden")
	}
	// A server that only shows the right root, without a certificate from it.
	forged := stranger.Server()
	pair := *stranger.pair.Load()
	pair.Certificate = append(pair.Certificate[:1:1], ca.Cert.Raw)
	stranger.pair.Store(&pair)
	if _, err := handshake(forged, JoinClient(Fingerprint(ca.Cert), &root)); err == nil {
		t.Error("a forged server was accepted")
	}
}

func TestRenewal(t *testing.T) {
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	server, client := identity(t, ca, 1), identity(t, ca, 7)
	config := client.Client() // made before the renewal, as in a running agent
	first := client.Leaf()
	if left := time.Until(client.RenewAt()); left < 200*day || left > 250*day {
		t.Errorf("renews in %v", left)
	}
	client.Replace(identity(t, ca, 7))
	s, err := handshake(server.Server(), config)
	if err != nil {
		t.Fatal(err)
	}
	if got := Fingerprint(s.PeerCertificates[0]); got == Fingerprint(first) || got != Fingerprint(client.Leaf()) {
		t.Error("the client still uses the old certificate")
	}
}
