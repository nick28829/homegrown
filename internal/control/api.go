package control

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"time"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/network"
	"homegrown.tech/internal/pki"
)

func nodeAddress(s garden.Settings, id int) netip.Addr { return network.Address(s.Range, id) }

func certHash(certPEM []byte) (string, error) {
	b, _ := pem.Decode(certPEM)
	if b == nil {
		return "", errors.New("damaged certificate")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return "", err
	}
	return pki.Fingerprint(c), nil
}

// addresses lists where a new server can reach the garden. Servers that are
// not part of the control plane pass requests on.
func (s *Server) addresses(st garden.Status) []string {
	var all []string
	seen := map[netip.Addr]bool{}
	add := func(a netip.Addr) {
		if !seen[a] && len(all) < 8 {
			seen[a] = true
			all = append(all, netip.AddrPortFrom(a, garden.Port).String())
		}
	}
	for _, n := range st.Nodes {
		if n.Alive {
			for _, a := range n.Public {
				add(a)
			}
		}
	}
	for _, a := range s.cfg.Addresses() {
		add(a)
	}
	return all
}

// Nodes returns the API for servers and new servers.
func (s *Server) Nodes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /v1/join", handle(func(r *http.Request) (any, error) {
		var q garden.JoinRequest
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			return nil, failure{400, "damaged request"}
		}
		return s.join(r.Context(), q)
	}))
	m.HandleFunc("POST /v1/report", handle(func(r *http.Request) (any, error) {
		id, hash, err := caller(r)
		if err != nil {
			return nil, err
		}
		var p garden.Report
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			return nil, failure{400, "damaged request"}
		}
		return s.report(r.Context(), id, hash, p)
	}))
	m.HandleFunc("POST /v1/certs", handle(func(r *http.Request) (any, error) {
		id, hash, err := caller(r)
		if err != nil {
			return nil, err
		}
		var q garden.CertRequest
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			return nil, failure{400, "damaged request"}
		}
		return s.certs(r.Context(), id, hash, q)
	}))
	m.HandleFunc("POST /v1/renew", handle(func(r *http.Request) (any, error) {
		id, hash, err := caller(r)
		if err != nil {
			return nil, err
		}
		var csr []byte
		if err := json.NewDecoder(r.Body).Decode(&csr); err != nil {
			return nil, failure{400, "damaged request"}
		}
		return s.renew(r.Context(), id, hash, csr)
	}))
	m.HandleFunc("GET /v1/key", handle(func(r *http.Request) (any, error) {
		id, hash, err := caller(r)
		if err != nil {
			return nil, err
		}
		return s.shareKey(r.Context(), id, hash)
	}))
	m.HandleFunc("GET /v1/status", handle(func(r *http.Request) (any, error) {
		id, hash, err := caller(r)
		if err != nil {
			return nil, err
		}
		st, err := s.status(r.Context())
		if err != nil {
			return nil, err
		}
		for _, n := range st.Nodes {
			if n.ID == id && n.Uses(hash) {
				return st, nil
			}
		}
		return nil, failure{403, "this server is not part of the garden any more"}
	}))
	return m
}

// caller returns which server sent the request. TLS has checked the
// certificate already, but not whether the server was removed since.
func caller(r *http.Request) (int, string, error) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		return 0, "", failure{401, "only servers of the garden may do this"}
	}
	c := r.TLS.PeerCertificates[0]
	id, err := pki.NodeID(c)
	if err != nil {
		return 0, "", failure{401, err.Error()}
	}
	return id, pki.Fingerprint(c), nil
}

func handle(f func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		v, err := f(r)
		WriteResult(w, v, err)
	}
}

// WriteResult sends the answer of an API call.
func WriteResult(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		var f failure
		if !errors.As(err, &f) {
			// Usually there is no majority of voters.
			log.Printf("api: %v", err)
			f = failure{503, "the control plane is not available: " + err.Error()}
		}
		w.WriteHeader(f.code)
		e := garden.Error{Error: f.text}
		if f == errNeedCode {
			e.Need = garden.NeedCode
		}
		v = e
	}
	if c, ok := v.(cookied); ok {
		http.SetCookie(w, &c.cookie)
		v = c.v
	}
	_ = json.NewEncoder(w).Encode(v)
}

// Unavailable is the answer of a server that cannot serve the API now.
func Unavailable(others string) error {
	if others == "" {
		return failure{503, "the control plane is not available"}
	}
	return failure{503, "this server cannot do that at the moment. Try it on: " + others}
}

// NotFound turns an error into an answer.
func NotFound(err error) error {
	if err == nil {
		return nil
	}
	return failure{404, err.Error()}
}

// FromControlPlane checks that a voting server sent the request. Other servers
// must not read what they do not run.
func FromControlPlane(r *http.Request, v garden.View) error {
	id, hash, err := caller(r)
	if err != nil {
		return err
	}
	n, ok := v.Node(id)
	for _, m := range v.Members {
		if ok && m.ID == id && !m.Learner && n.Uses(hash) {
			return nil
		}
	}
	return failure{403, "only the control plane may do this"}
}

// Unreachable is the answer when no server of the control plane replied.
func Unreachable(err error) error { return failure{503, err.Error()} }

// Conflict is the answer if something is not possible as things are.
func Conflict(why string) error { return failure{409, why} }
