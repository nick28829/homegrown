package network

import (
	"net/netip"
	"testing"
)

// A wrong checksum would only show up on real networks, because virtual
// links do not check it.
func TestChecksum(t *testing.T) {
	src, dst := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("198.51.100.7")
	for _, payload := range []string{"", "a", "HGN1 odd", "HGN1 even"} {
		b := append([]byte{0xca, 0x6c, 0xca, 0x6c, 0, byte(8 + len(payload)), 0, 0}, payload...)
		sum := checksum(src, dst, b)
		b[6], b[7] = byte(sum>>8), byte(sum)
		// Over a packet with a correct checksum, the sum is zero, which is
		// written as 0xffff.
		if got := checksum(src, dst, b); got != 0xffff {
			t.Errorf("%q: checksum %#x is wrong: %#x", payload, sum, got)
		}
	}
}
