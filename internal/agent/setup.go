package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"homegrown.tech/internal/control"
	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/network"
	"homegrown.tech/internal/pki"
	"homegrown.tech/internal/system"
)

// Server describes the server that creates or joins a garden.
type Server struct {
	Name   string
	Site   string
	Public []netip.Addr
}

// Exists reports whether this server is already part of a garden.
func Exists(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, fileIdentity))
	return !errors.Is(err, fs.ErrNotExist)
}

// Create prepares this server as the first one of a new garden.
func Create(dir string, srv Server, settings garden.Settings) error {
	if err := garden.CheckName(srv.Name); err != nil {
		return err
	}
	if err := garden.CheckName(srv.Site); err != nil {
		return fmt.Errorf("site: %w", err)
	}
	const id = 1
	ca, err := pki.NewCA()
	if err != nil {
		return err
	}
	caKey, err := ca.KeyPEM()
	if err != nil {
		return err
	}
	root := pki.CertPEM(ca.Cert.Raw)
	key, csr, err := pki.NewKey()
	if err != nil {
		return err
	}
	cert, err := ca.Sign(csr, id, network.Address(settings.Range, id))
	if err != nil {
		return err
	}
	tls, err := pki.ParseIdentity(root, cert, key)
	if err != nil {
		return err
	}
	wg, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		return err
	}
	node := garden.Node{
		ID: id, Name: srv.Name, Site: srv.Site, Public: srv.Public, Joined: time.Now().UTC(),
		PublicKey: wg.PublicKey().String(), CertHash: pki.Fingerprint(tls.Leaf()),
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	boot := control.Bootstrap{CACert: root, CAKey: caKey, Settings: settings, Node: node}
	if err := system.WriteJSON(filepath.Join(dir, fileBootstrap), boot); err != nil {
		return err
	}
	return store(dir, Identity{id, srv.Name, wg.String()}, root, cert, key,
		garden.View{Settings: settings, Nodes: []garden.Node{node}})
}

// store writes the identity last, because it marks the setup as complete.
func store(dir string, id Identity, root, cert, key []byte, v garden.View) error {
	for _, f := range []struct {
		name string
		data []byte
	}{{fileRoot, root}, {fileCert, slices.Concat(cert, key)}} {
		if err := system.WriteFile(filepath.Join(dir, f.name), f.data); err != nil {
			return err
		}
	}
	if err := system.WriteJSON(filepath.Join(dir, fileView), v); err != nil {
		return err
	}
	return system.WriteJSON(filepath.Join(dir, fileIdentity), id)
}

// Join adds this server to the garden of the token.
func Join(ctx context.Context, dir string, t garden.Token, srv Server) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Keep the keys, so that the join can be repeated if the answer is lost.
	var keys struct {
		WireGuard string
		Key, CSR  []byte
	}
	pending := filepath.Join(dir, "join.json")
	if err := system.ReadJSON(pending, &keys); err != nil {
		wg, err := wgtypes.GeneratePrivateKey()
		if err != nil {
			return err
		}
		key, csr, err := pki.NewKey()
		if err != nil {
			return err
		}
		keys.WireGuard, keys.Key, keys.CSR = wg.String(), key, csr
		if err := system.WriteJSON(pending, keys); err != nil {
			return err
		}
	}
	wg, err := wgtypes.ParseKey(keys.WireGuard)
	if err != nil {
		return err
	}
	var root []byte
	c := &client{http.Client{Transport: &http.Transport{
		TLSClientConfig: pki.JoinClient(t.Fingerprint, &root),
		DialContext:     (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
	}}}
	var resp garden.JoinResponse
	err = c.call(ctx, addrs(t.Addresses), "POST", "/v1/join", garden.JoinRequest{
		Secret: t.Secret, Name: srv.Name, Site: srv.Site, Public: srv.Public,
		PublicKey: wg.PublicKey().String(), CSR: keys.CSR,
	}, &resp)
	if err != nil {
		return err
	}
	if err := store(dir, Identity{resp.ID, srv.Name, keys.WireGuard}, root, resp.Cert, keys.Key, resp.View); err != nil {
		return err
	}
	return os.Remove(pending)
}

// Reset deletes everything the agent stored.
func Reset(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
