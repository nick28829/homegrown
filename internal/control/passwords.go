package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// Cost of a password hash, as OWASP recommends for Argon2id.
const (
	hashMemory = 19 * 1024 // KB
	hashTime   = 2
	hashLen    = 32
	hashPrefix = "argon2id$19456$2$1$"
)

// hashing limits how much memory strangers can make a server use.
var hashing = make(chan struct{}, 2)

func derive(ctx context.Context, password string, salt []byte) ([]byte, error) {
	select {
	case hashing <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(5 * time.Second):
		return nil, failure{429, "too many people sign in at the moment, try again"}
	}
	defer func() { <-hashing }()
	return argon2.IDKey([]byte(password), salt, hashTime, hashMemory, 1, hashLen), nil
}

func hashPassword(ctx context.Context, password string) (string, error) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // never fails
	key, err := derive(ctx, password, salt)
	e := base64.RawStdEncoding
	return hashPrefix + e.EncodeToString(salt) + "$" + e.EncodeToString(key), err
}

// checkPassword takes the same time when there is no such user, so that
// nobody learns who has an account.
func checkPassword(ctx context.Context, hash, password string) (bool, error) {
	rest, ok := strings.CutPrefix(hash, hashPrefix)
	s, k, _ := strings.Cut(rest, "$")
	salt, err1 := base64.RawStdEncoding.DecodeString(s)
	want, err2 := base64.RawStdEncoding.DecodeString(k)
	ok = ok && err1 == nil && err2 == nil && len(want) == hashLen
	if !ok {
		salt, want = make([]byte, 16), make([]byte, hashLen)
	}
	got, err := derive(ctx, password, salt)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1 && ok, nil
}

// attempts slows down guessing. It counts per name and address, so that a
// stranger cannot lock someone else out.
type attempts struct {
	mu  sync.Mutex
	all map[string]attempt
}

type attempt struct {
	failed int
	last   time.Time
}

const (
	freeAttempts = 5
	attemptPause = 30 * time.Second
	maxAttempts  = 10000 // to remember
)

func (a *attempts) allowed(key string, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.all[key]
	if wait := attemptPause - now.Sub(t.last); t.failed >= freeAttempts && wait > 0 {
		return failure{429, fmt.Sprintf("too many failed attempts, try again in %d seconds", int(wait.Seconds())+1)}
	}
	return nil
}

func (a *attempts) add(key string, ok bool, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ok {
		delete(a.all, key)
		return
	}
	if len(a.all) >= maxAttempts {
		for k, t := range a.all {
			if now.Sub(t.last) > attemptPause {
				delete(a.all, k)
			}
		}
		if len(a.all) >= maxAttempts {
			clear(a.all)
		}
	}
	if a.all == nil {
		a.all = map[string]attempt{}
	}
	t := a.all[key]
	if now.Sub(t.last) > time.Hour {
		t.failed = 0
	}
	a.all[key] = attempt{t.failed + 1, now}
}
