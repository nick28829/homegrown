package workload

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"homegrown.tech/internal/garden"
)

// linkPrefix starts the names of the containers' network devices.
const linkPrefix = "hgc"

// rules returns the firewall as nftables reads it. Each container has its own
// link to the server, so all of its traffic passes these rules.
func rules(r netip.Prefix, node int, all []garden.Endpoint) string {
	b := r.Addr().As4()
	b[2] = byte(node)
	own := netip.PrefixFrom(netip.AddrFrom4(b), 24)
	projects := map[string][]string{}
	for _, e := range all {
		projects[e.Project] = append(projects[e.Project], e.Address.String())
	}
	var names []string
	for p := range projects {
		names = append(names, p)
	}
	slices.Sort(names)
	var sets, allow strings.Builder
	for i, p := range names {
		slices.Sort(projects[p])
		_, _ = fmt.Fprintf(&sets, "  set p%d { type ipv4_addr; elements = { %s }; }\n", i, strings.Join(slices.Compact(projects[p]), ", "))
		_, _ = fmt.Fprintf(&allow, "    ip saddr @p%d ip daddr @p%d accept\n", i, i)
	}
	return fmt.Sprintf(`table ip homegrown
delete table ip homegrown
table ip homegrown {
%[1]s
  chain forward {
    type filter hook forward priority filter; policy accept;
    iifname != "%[3]s*" oifname != "%[3]s*" accept
    ct state established,related accept
    # Among other things, this is where clouds hand out credentials.
    ip daddr 169.254.0.0/16 drop
%[2]s
    # The servers themselves reach all containers.
    iifname "wg0" ip saddr & 0.0.0.255 == 0.0.0.1 accept
    ip daddr %[4]s drop
    oifname "%[3]s*" drop
  }
  chain input {
    type filter hook input priority filter; policy accept;
    ct state established,related accept
    iifname "%[3]s*" meta l4proto { tcp, udp } th dport 53 accept
    iifname "%[3]s*" icmp type echo-request accept
    iifname "%[3]s*" drop
    # Containers of other servers may not use this server's services.
    iifname "wg0" ip saddr & 0.0.0.255 != 0.0.0.1 drop
  }
  chain nat {
    type nat hook postrouting priority srcnat; policy accept;
    ip saddr %[5]s ip saddr & 0.0.0.255 != 0.0.0.1 ip daddr != %[4]s masquerade
  }
}
`, sets.String(), allow.String(), linkPrefix, r.Masked(), own)
}
