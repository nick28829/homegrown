// Package control is the garden's control plane. It runs on 1, 3 or 5 servers,
// which keep its data in etcd.
package control

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
	"go.etcd.io/etcd/server/v3/etcdserver/api/v3client"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/network"
	"homegrown.tech/internal/pki"
)

const peerPort = 2380

type Config struct {
	ID    int
	Dir   string // for etcd's data
	Range netip.Prefix
	// PEM files of this server and the garden.
	CertFile, KeyFile, RootFile string
	// Members must include this server. It is empty for a new garden.
	Members []garden.Member
	// Addresses returns where a new server may reach this one.
	Addresses func() []netip.Addr
	Images    Images
	Name      string // of this server
	// Logs reads the output of a container on any server.
	Logs func(ctx context.Context, r garden.Replica) (string, error)
	// VaultFile holds the key for secrets, and FetchKey asks other servers of
	// the control plane for it.
	VaultFile string
	// Recover makes this server the only one of the control plane.
	Recover  bool
	FetchKey func(ctx context.Context) ([]byte, error)
}

type Server struct {
	cfg  Config
	etcd *embed.Etcd
	db   *clientv3.Client
	stop context.CancelFunc

	attempts attempts // to sign in
	cleaned  time.Time
	vault    vault
}

// Self describes this server as a member with a vote.
func (s *Server) Self() garden.Member {
	return garden.Member{ID: s.cfg.ID, Name: memberName(s.cfg.ID), PeerURL: peerURL(s.cfg.Range, s.cfg.ID), Etcd: uint64(s.etcd.Server.MemberID())}
}

// Outdated reports whether this server's data is from an earlier membership.
// Those who are added again have no vote until they have all data.
func (s *Server) Outdated(members []garden.Member) bool {
	for _, m := range members {
		if m.ID == s.cfg.ID {
			return m.Learner && m.Etcd != 0 && m.Etcd != uint64(s.etcd.Server.MemberID())
		}
	}
	return false
}

func memberName(id int) string { return "node-" + strconv.Itoa(id) }

func peerURL(r netip.Prefix, id int) string {
	return "https://" + netip.AddrPortFrom(network.Address(r, id), peerPort).String()
}

// Start runs this server's part of the control plane.
func Start(cfg Config) (*Server, error) {
	c := embed.NewConfig()
	c.Name = memberName(cfg.ID)
	c.Dir = cfg.Dir
	u, err := url.Parse(peerURL(cfg.Range, cfg.ID))
	if err != nil {
		return nil, err
	}
	c.ListenPeerUrls, c.AdvertisePeerUrls = []url.URL{*u}, []url.URL{*u}
	// Nobody but this process uses etcd, so it does not listen for clients.
	c.ListenClientUrls = nil
	c.PeerTLSInfo.CertFile = cfg.CertFile
	c.PeerTLSInfo.KeyFile = cfg.KeyFile
	c.PeerTLSInfo.TrustedCAFile = cfg.RootFile
	c.PeerTLSInfo.ClientCertAuth = true
	c.InitialCluster = c.Name + "=" + u.String()
	if len(cfg.Members) > 0 {
		c.ClusterState = embed.ClusterStateFlagExisting
		var all []string
		for _, m := range cfg.Members {
			all = append(all, memberName(m.ID)+"="+m.PeerURL)
		}
		c.InitialCluster = strings.Join(all, ",")
	}
	c.ForceNewCluster = cfg.Recover
	// A connection may pause for about 3 s when its path changes. That must
	// not cause an election.
	c.TickMs, c.ElectionMs = 500, 5000
	c.MaxLearners = 5
	c.MaxTxnOps = 2 * maxChanges
	c.AutoCompactionMode, c.AutoCompactionRetention = "periodic", "1h"
	c.LogLevel = "error"
	z := zap.NewProductionConfig()
	z.Level = zap.NewAtomicLevelAt(zapcore.ErrorLevel)
	z.Encoding, z.EncoderConfig = "console", zap.NewDevelopmentEncoderConfig()
	z.DisableStacktrace = true
	logger, err := z.Build()
	if err != nil {
		return nil, err
	}
	c.ZapLoggerBuilder = embed.NewZapLoggerBuilder(logger.Named("etcd"))
	e, err := embed.StartEtcd(c)
	if err != nil {
		return nil, fmt.Errorf("etcd: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{cfg: cfg, etcd: e, db: v3client.New(e.Server), stop: cancel}
	go s.controller(ctx)
	return s, nil
}

// Close hands leadership over and stops.
func (s *Server) Close() {
	s.stop()
	s.etcd.Close()
}

// Stopped reports whether etcd has stopped by itself, for example because this
// server was removed.
func (s *Server) Stopped() bool {
	select {
	case <-s.etcd.Server.StopNotify():
		return true
	default:
		return false
	}
}

// Started reports whether this server takes part and is up to date.
func (s *Server) Started() bool {
	select {
	case <-s.etcd.Server.ReadyNotify():
		return !s.Stopped() && s.etcd.Server.Leader() != 0
	default:
		return false
	}
}

// Serving reports whether this server can answer API requests.
func (s *Server) Serving() bool { return s.Started() && !s.etcd.Server.IsLearner() }

// members lists who stores the control plane's data.
func (s *Server) members(ctx context.Context) ([]garden.Member, map[int]uint64, error) {
	r, err := s.db.MemberList(ctx)
	if err != nil {
		return nil, nil, err
	}
	var all []garden.Member
	ids := map[int]uint64{}
	for _, m := range r.Members {
		id, err := memberNode(m.PeerURLs)
		if err != nil {
			return nil, nil, err
		}
		all = append(all, garden.Member{ID: id, Name: memberName(id), PeerURL: m.PeerURLs[0], Learner: m.IsLearner, Etcd: m.ID})
		ids[id] = m.ID
	}
	return all, ids, nil
}

// memberNode finds the server by its private address, because new members do
// not have a name yet.
func memberNode(urls []string) (int, error) {
	if len(urls) != 1 {
		return 0, errors.New("unexpected addresses of an etcd member")
	}
	u, err := url.Parse(urls[0])
	if err != nil {
		return 0, err
	}
	a, err := netip.ParseAddr(u.Hostname())
	if err != nil || !a.Is4() {
		return 0, fmt.Errorf("unexpected address %q of an etcd member", urls[0])
	}
	return int(a.As4()[2]), nil
}

func (s *Server) isLeader() bool {
	return s.Started() && s.etcd.Server.Leader() == s.etcd.Server.MemberID()
}

// controller keeps the garden in its desired state. It works on the leader.
func (s *Server) controller(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		if s.Started() {
			if err := s.unlock(c); err != nil && ctx.Err() == nil {
				log.Printf("control: %v", err)
			}
		}
		if !s.isLeader() {
			cancel()
			continue
		}
		if err := s.reconcile(c); err != nil {
			log.Printf("control: %v", err)
		}
		cancel()
	}
}

func (s *Server) reconcile(ctx context.Context) error {
	st, err := s.status(ctx)
	if err != nil {
		return err
	}
	if err := s.scheduleApps(ctx, st); err != nil {
		return err
	}
	if now := time.Now(); now.Sub(s.cleaned) > cleanEvery {
		if err := s.clean(ctx, now.UTC()); err != nil {
			return err
		}
		s.cleaned = now
	}
	members, ids, err := s.members(ctx)
	if err != nil {
		return err
	}
	a := nextAction(st, members, s.cfg.ID, time.Now())
	var done string
	switch a.kind {
	case "add":
		done = "stores the control plane's data from now on"
		_, err = s.db.MemberAddAsLearner(ctx, []string{peerURL(s.cfg.Range, a.node)})
	case "promote":
		done = "has a vote"
		_, err = s.db.MemberPromote(ctx, ids[a.node])
	case "remove":
		done = "no longer stores the control plane's data"
		_, err = s.db.MemberRemove(ctx, ids[a.node])
	}
	if a.kind != "" {
		if err != nil {
			return fmt.Errorf("%s server %d: %w", a.kind, a.node, err)
		}
		log.Printf("control: server %d %s", a.node, done)
		return nil // look at the result before doing anything else
	}
	if st.Reboot != nil {
		if rebootDone(st) {
			log.Printf("control: server %d is back", st.Reboot.Node)
			return s.finishReboot(ctx)
		}
		return nil
	}
	if id := nextReboot(st, time.Now()); id != 0 {
		log.Printf("control: server %d may restart for updates", id)
		return s.startReboot(ctx, st, id)
	}
	return nil
}

// firstProject is what the commands use unless told otherwise.
const firstProject = "default"

// Bootstrap is the content of a new garden.
type Bootstrap struct {
	CACert, CAKey []byte
	Settings      garden.Settings
	Node          garden.Node
}

// Init fills a new garden. It does nothing if that has already happened.
func (s *Server) Init(ctx context.Context, b Bootstrap) error {
	return s.create(ctx, map[string]any{
		keyCA:                      storedCA{b.CACert, b.CAKey},
		keySettings:                b.Settings,
		nodeKey(b.Node.ID):         b.Node,
		keyProjects + firstProject: garden.Project{Name: firstProject, Created: b.Node.Joined},
	})
}

func (s *Server) ca(ctx context.Context) (*pki.CA, error) {
	var c storedCA
	if err := s.get(ctx, keyCA, &c); err != nil {
		return nil, err
	}
	return pki.ParseCA(c.Cert, c.Key)
}
