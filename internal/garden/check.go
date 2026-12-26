package garden

import (
	"errors"
	"fmt"
	"regexp"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

var name = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CheckName accepts names that also work in DNS.
func CheckName(s string) error {
	if !name.MatchString(s) {
		return fmt.Errorf("%q is not a valid name. Use lower-case letters, digits and hyphens", s)
	}
	return nil
}

// CheckKey accepts WireGuard's public keys.
func CheckKey(s string) error {
	if k, err := wgtypes.ParseKey(s); err != nil || k == (wgtypes.Key{}) {
		return errors.New("invalid public key")
	}
	return nil
}
