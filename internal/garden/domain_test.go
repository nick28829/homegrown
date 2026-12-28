package garden

import (
	"strings"
	"testing"
)

func TestCheckDomain(t *testing.T) {
	for _, d := range []string{"shop.example.com", "a.b", "xn--bcher-kva.example", "1.example.com"} {
		if err := CheckDomain(d); err != nil {
			t.Error(err)
		}
	}
	for _, d := range []string{"", "localhost", "Shop.example.com", "*.example.com", "https://example.com", "example.com/x", "10.0.0.1", "a..b", "-a.com", "a.com.", "a b.com", strings.Repeat("a", 64) + ".com"} {
		if CheckDomain(d) == nil {
			t.Errorf("%q was accepted", d)
		}
	}
}
