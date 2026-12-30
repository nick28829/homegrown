// Package garden defines what the servers of a garden tell each other.
package garden

import (
	"net/netip"
	"time"

	"homegrown.tech/internal/network"
)

const (
	// Port is the TCP port of the API on every server.
	Port = 7443
	// MaxID limits the number of servers, because each has its own subnet.
	MaxID = 250
)

// Node is one server of the garden.
type Node struct {
	ID        int
	Name      string
	Site      string
	PublicKey string // WireGuard
	CertHash  string // of the certificate the server must use
	// NextCertHash is of a new certificate that the server has not used yet.
	NextCertHash string `json:",omitempty"`
	Public       []netip.Addr
	Joined       time.Time
	TokenHash    string    `json:",omitempty"` // lets a server repeat a join whose answer got lost
	Rebooted     time.Time `json:",omitzero"`  // last restart that Homegrown caused
}

// Uses reports whether this is the hash of a certificate of the server.
func (n Node) Uses(hash string) bool {
	return hash != "" && (hash == n.CertHash || hash == n.NextCertHash)
}

// Report is what a server says about itself every few seconds.
type Report struct {
	Node           int
	At             time.Time // set by the control plane
	Version        string
	OS             string
	Kernel         string
	BootID         string
	RebootRequired bool
	SlowDisk       bool // on an SD card, which etcd would wear out
	ControlReady   bool // takes part in the control plane and is up to date
	Paths          map[int]network.Status
	Arch           string // as Go calls it
	MemoryMB       int
	DiskFreeMB     int            `json:",omitempty"` // where images and volumes are
	Runtime        string         `json:",omitempty"` // why this server cannot run containers
	Replicas       []ReplicaState `json:",omitempty"`
	Gateway        *GatewayState  `json:",omitempty"` // if it is one
}

// Member is a server that stores the control plane's data.
type Member struct {
	ID      int // of the node
	Name    string
	PeerURL string
	Learner bool // receives the data but does not vote yet
	// Etcd changes when a server is removed and added again. Its data from
	// before is useless then.
	Etcd uint64 `json:",string,omitempty"`
}

// Settings apply to the whole garden.
type Settings struct {
	Range netip.Prefix // private addresses, fixed when the garden is created
	// Window is when servers may restart for updates, in UTC.
	Window Window
	// ReplaceAfter is how long a voting server may be away before another
	// one takes over its vote.
	ReplaceAfter time.Duration
	// Domain is where people reach the garden itself.
	Domain string `json:",omitempty"`
}

// View is the control plane's answer to a report.
type View struct {
	Settings Settings
	Nodes    []Node
	Members  []Member
	Reboot   bool // the server should restart now
	// Replicas are the containers that this server should run.
	Replicas  []Replica
	Endpoints []Endpoint // all containers of the garden
	Gateways  []int      `json:",omitempty"` // servers that accept traffic from the internet
	Routes    []Route    `json:",omitempty"` // only for gateways
	// Secrets and Registries are those that this server's containers need,
	// by SecretKey and by project/host.
	Secrets    map[string]string   `json:",omitempty"`
	Registries map[string]Registry `json:",omitempty"`
	Volumes    []Volume            `json:",omitempty"` // on this server
}

// Reboot is the permission of one server to restart.
type Reboot struct {
	Node   int
	BootID string // before the restart
	At     time.Time
	// Ready is set once the server's containers run elsewhere.
	Ready bool
}

// Status describes the whole garden for people.
type Status struct {
	Settings Settings
	Nodes    []NodeStatus
	Reboot   *Reboot `json:",omitempty"`
	Leader   int
}

type NodeStatus struct {
	Node
	Alive   bool
	Voter   bool
	Learner bool
	Gateway bool
	Report  Report
}

// JoinRequest asks to add a server.
type JoinRequest struct {
	Secret    string
	Name      string
	Site      string
	PublicKey string
	CSR       []byte
	Public    []netip.Addr
}

type JoinResponse struct {
	ID   int
	Cert []byte
	View View
}

// Error is the API's answer when something went wrong.
type Error struct {
	Error string
	Need  string `json:",omitempty"` // what would help, for example NeedCode
}

// NeedCode means that the password is right, but a code is missing.
const NeedCode = "code"

func (v View) Node(id int) (Node, bool) {
	for _, n := range v.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return Node{}, false
}

// Peers lists the servers for the private network.
func (v View) Peers() []network.Peer {
	var p []network.Peer
	for _, n := range v.Nodes {
		p = append(p, network.Peer{ID: n.ID, Name: n.Name, PublicKey: n.PublicKey, Public: n.Public})
	}
	return p
}
