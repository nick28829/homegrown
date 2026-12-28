package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/certmagic"

	"homegrown.tech/internal/garden"
)

// storage keeps certificates in the control plane, so that all gateways use
// the same ones. A copy on the disk serves while the control plane is away.
type storage struct {
	call   func(ctx context.Context, q garden.CertRequest) (garden.CertResponse, error)
	copies *certmagic.FileStorage
	holder string // of locks

	mu    sync.Mutex
	away  time.Time         // when the control plane last did not answer
	locks map[string]func() // stop extending
}

func newStorage(cfg Config) *storage {
	return &storage{call: cfg.Certs, copies: &certmagic.FileStorage{Path: cfg.Dir}, holder: rand.Text(), locks: map[string]func(){}}
}

// copied reports whether a key is worth a copy, unlike what only matters while
// a certificate is requested.
func copied(key string) bool { return strings.HasPrefix(key, "certificates/") }

func (s *storage) Store(ctx context.Context, key string, value []byte) error {
	if _, err := s.call(ctx, garden.CertRequest{Op: garden.CertStore, Key: key, Value: value}); err != nil {
		return err
	}
	if !copied(key) {
		return nil
	}
	return s.copies.Store(ctx, key, value)
}

const (
	// The control plane gets less time when there is a copy, and is then left
	// alone for a moment. Otherwise a site would stay offline for long after a
	// restart.
	patience = 4 * time.Second
	leave    = 30 * time.Second
)

var errAway = errors.New("the control plane did not answer")

// load asks the control plane for a value, unless a copy has to do.
func (s *storage) load(ctx context.Context, key string) (garden.CertResponse, error) {
	if copied(key) && s.copies.Exists(ctx, key) {
		s.mu.Lock()
		away := time.Since(s.away) < leave
		s.mu.Unlock()
		if away {
			return garden.CertResponse{}, errAway
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, patience)
		defer cancel()
	}
	a, err := s.call(ctx, garden.CertRequest{Op: garden.CertLoad, Key: key})
	if err != nil {
		s.mu.Lock()
		s.away = time.Now()
		s.mu.Unlock()
	}
	return a, err
}

func (s *storage) Load(ctx context.Context, key string) ([]byte, error) {
	a, err := s.load(ctx, key)
	if err != nil {
		if b, e := s.copies.Load(ctx, key); e == nil {
			return b, nil
		}
		return nil, err // not "does not exist", which would request a new one
	}
	if !a.Found {
		return nil, fs.ErrNotExist
	}
	if !copied(key) {
		return a.Value, nil
	}
	return a.Value, s.copies.Store(ctx, key, a.Value)
}

func (s *storage) Delete(ctx context.Context, key string) error {
	if _, err := s.call(ctx, garden.CertRequest{Op: garden.CertDelete, Key: key}); err != nil {
		return err
	}
	if err := s.copies.Delete(ctx, key); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (s *storage) Exists(ctx context.Context, key string) bool {
	_, err := s.Stat(ctx, key)
	return err == nil
}

func (s *storage) List(ctx context.Context, prefix string, recursive bool) ([]string, error) {
	a, err := s.call(ctx, garden.CertRequest{Op: garden.CertList, Key: prefix})
	if err != nil {
		return nil, err
	}
	var keys []string
	seen := map[string]bool{}
	for _, k := range a.Keys {
		name := k.Key
		if !recursive {
			rest := strings.TrimPrefix(strings.TrimPrefix(name, strings.TrimSuffix(prefix, "/")), "/")
			first, _, _ := strings.Cut(rest, "/")
			name = path.Join(prefix, first)
		}
		if !seen[name] {
			seen[name] = true
			keys = append(keys, name)
		}
	}
	if len(keys) == 0 {
		return nil, fs.ErrNotExist
	}
	return keys, nil
}

func (s *storage) Stat(ctx context.Context, key string) (certmagic.KeyInfo, error) {
	a, err := s.load(ctx, key)
	if err != nil {
		return s.copies.Stat(ctx, key)
	}
	if a.Found && len(a.Keys) == 1 {
		return certmagic.KeyInfo{Key: key, Modified: time.Unix(a.Keys[0].Modified, 0), Size: a.Keys[0].Size, IsTerminal: true}, nil
	}
	if a, err = s.call(ctx, garden.CertRequest{Op: garden.CertList, Key: key}); err != nil {
		return certmagic.KeyInfo{}, err
	}
	if len(a.Keys) == 0 {
		return certmagic.KeyInfo{}, fs.ErrNotExist
	}
	return certmagic.KeyInfo{Key: key}, nil
}

// Lock waits until this gateway has the lock, and extends it until Unlock.
func (s *storage) Lock(ctx context.Context, name string) error {
	q := garden.CertRequest{Op: garden.CertLock, Key: name, Holder: s.holder + rand.Text()}
	for {
		a, err := s.call(ctx, q)
		if err == nil && a.Found {
			break
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(time.Second):
		}
	}
	extend, cancel := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		for {
			select {
			case <-extend.Done():
				return
			case <-time.After(8 * time.Second):
				_, _ = s.call(extend, q) // the next attempt may work
			}
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.locks[name] = func() {
		cancel()
		q.Op = garden.CertUnlock
		c, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		_, _ = s.call(c, q) // otherwise it expires
	}
	return nil
}

func (s *storage) Unlock(_ context.Context, name string) error {
	s.mu.Lock()
	release := s.locks[name]
	delete(s.locks, name)
	s.mu.Unlock()
	if release == nil {
		return errors.New("this lock is not held")
	}
	release()
	return nil
}
