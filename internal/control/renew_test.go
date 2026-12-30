package control

import (
	"testing"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/pki"
)

func TestRenew(t *testing.T) {
	s := testServer(t)
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ca.KeyPEM()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	window, err := garden.ParseWindow("always")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Init(ctx, Bootstrap{CACert: pki.CertPEM(ca.Cert.Raw), CAKey: key, Settings: garden.Settings{Range: s.cfg.Range, Window: window},
		Node: garden.Node{ID: 1, Name: "one", CertHash: "old"}}); err != nil {
		t.Fatal(err)
	}
	_, csr, err := pki.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	accepted := func(hash string) bool {
		_, err := s.report(ctx, 1, hash, garden.Report{})
		return err == nil
	}
	renew := func(hash string) string {
		cert, err := s.renew(ctx, 1, hash, csr)
		if err != nil {
			t.Fatal(err)
		}
		next, err := certHash(cert)
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	lost := renew("old") // the answer does not arrive
	if !accepted("old") {
		t.Fatal("the old certificate ended before the new one was used")
	}
	next := renew("old")
	if accepted(lost) {
		t.Error("a certificate that was replaced before its use is accepted")
	}
	if !accepted(next) || accepted("old") || !accepted(next) {
		t.Error("the new certificate did not replace the old one")
	}
	if _, err := s.renew(ctx, 1, "old", csr); err == nil {
		t.Error("the old certificate can still be renewed")
	}
	if _, err := s.renew(ctx, 2, next, csr); err == nil {
		t.Error("a server got the certificate of another one")
	}
}
