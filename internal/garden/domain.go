package garden

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

const maxDomains = 20 // for each app

var domain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CheckDomain accepts names for which a public certificate can exist.
func CheckDomain(s string) error {
	switch {
	case strings.HasPrefix(s, "*."):
		return fmt.Errorf("%s: name each domain, wildcards are not supported yet", s)
	case strings.Contains(s, "://") || strings.Contains(s, "/"):
		return fmt.Errorf("%s: only the domain is needed, for example shop.example.com", s)
	case len(s) > 253 || !domain.MatchString(s):
		return fmt.Errorf("%q is not a domain in lower-case letters, for example shop.example.com", s)
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return fmt.Errorf("%s is an address, not a domain", s)
	}
	return nil
}

// Route tells gateways which app a domain leads to.
type Route struct {
	Domain  string
	Project string
	App     string
}

// GatewayState is what a gateway says about itself.
type GatewayState struct {
	Problem string `json:",omitempty"` // why it does not accept connections
	// Domains tells for each domain what is missing, or nothing if it works.
	Domains map[string]string `json:",omitempty"`
}

// DomainStatus describes a domain for people.
type DomainStatus struct {
	Name    string
	Ready   bool
	Message string `json:",omitempty"`
}

// Operations of gateways on the certificates that they share.
const (
	CertStore  = "store"
	CertLoad   = "load"
	CertDelete = "delete"
	CertList   = "list"
	CertLock   = "lock"
	CertUnlock = "unlock"
)

// CertRequest is one operation. Keys look like paths.
type CertRequest struct {
	Op     string
	Key    string
	Value  []byte `json:",omitempty"`
	Holder string `json:",omitempty"` // of the lock
}

type CertResponse struct {
	Found bool // or the lock belongs to the holder
	Value []byte
	Keys  []CertKey
}

type CertKey struct {
	Key      string
	Size     int64
	Modified int64 // Unix time
}
