package control

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // authenticator apps support nothing else
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
)

// The second factor is a code of an authenticator app, as in RFC 6238 with the
// values that all apps support.
const codeEvery = 30

func codeAt(secret []byte, step int64) string {
	h := hmac.New(sha1.New, secret)
	_ = binary.Write(h, binary.BigEndian, step) // never fails
	sum := h.Sum(nil)
	n := binary.BigEndian.Uint32(sum[sum[len(sum)-1]&15:]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1000000)
}

// matchCode returns the step of a code that is right now, or up to 30 s off.
// Codes up to the last one that was used do not count.
func matchCode(secret []byte, code string, last int64, now time.Time) (int64, bool) {
	code = strings.ReplaceAll(code, " ", "")
	for d := int64(-1); d <= 1; d++ {
		step := now.Unix()/codeEvery + d
		if step > last && subtle.ConstantTimeCompare([]byte(codeAt(secret, step)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

func factorPlace(user string) string { return keyUsers + user + "/factor" }

// errNeedCode is the answer to a right password without a code.
var errNeedCode = failure{401, "enter the code of your authenticator app"}

var errCode = failure{403, "the code is wrong or was already used. Wait for the next one"}

// checkFactor uses up a code and changes the user accordingly.
func (s *Server) checkFactor(u *garden.User, sealed []byte, code string) error {
	secret, err := s.vault.open(factorPlace(u.Name), sealed)
	if err != nil {
		return err
	}
	step, ok := matchCode(secret, code, u.Step, time.Now())
	if !ok {
		return errCode
	}
	u.Step = step
	return nil
}

// changeFactor changes a user who proves again who they are, because someone
// else may sit at their computer.
func (s *Server) changeFactor(ctx context.Context, by actor, action string, change func(u *garden.User) error) error {
	if by.user == "" {
		return failure{400, "only people have a second factor. Sign in with: homegrown login"}
	}
	key := "factor " + by.user
	if err := s.attempts.allowed(key, time.Now()); err != nil {
		return err
	}
	var u garden.User
	rev, err := s.getRev(ctx, keyUsers+by.user, &u)
	if err != nil {
		return err
	}
	err = change(&u)
	if err == nil || err == errCode || err == errPassword { //nolint:errorlint // these are never wrapped
		s.attempts.add(key, err == nil, time.Now())
	}
	if err != nil {
		return err
	}
	ok, err := s.change(ctx, garden.Change{By: by.name, Action: action}, []clientv3.Cmp{at(keyUsers+u.Name, rev)}, put(keyUsers+u.Name, u))
	if err == nil && !ok {
		err = failure{409, "the user was changed at the same time, try again"}
	}
	return err
}

var errPassword = failure{400, "the password is wrong"}

// newFactor prepares an authenticator app. It counts after its first code.
func (s *Server) newFactor(ctx context.Context, by actor, password string) (garden.Factor, error) {
	secret := make([]byte, 20)
	_, _ = rand.Read(secret) // never fails
	err := s.changeFactor(ctx, by, "prepare second factor", func(u *garden.User) error {
		if u.Factor != nil {
			return failure{409, "you already have a second factor. Turn it off first"}
		}
		if len(password) > 1000 {
			return errPassword
		}
		ok, err := checkPassword(ctx, u.Password, password)
		if err != nil {
			return err
		}
		if !ok {
			return errPassword
		}
		u.NewFactor, err = s.vault.seal(factorPlace(u.Name), secret)
		return err
	})
	if err != nil {
		return garden.Factor{}, err
	}
	st, err := s.status(ctx)
	if err != nil {
		return garden.Factor{}, err
	}
	name := by.user
	if d := st.Settings.Domain; d != "" {
		name += "@" + d
	}
	text := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
	return garden.Factor{Secret: text, URL: "otpauth://totp/" + url.PathEscape("Homegrown:"+name) + "?secret=" + text + "&issuer=Homegrown"}, nil
}

func (s *Server) startFactor(ctx context.Context, by actor, code string) error {
	return s.changeFactor(ctx, by, "turn second factor on", func(u *garden.User) error {
		if u.NewFactor == nil {
			return failure{409, "there is no new second factor to turn on"}
		}
		if err := s.checkFactor(u, u.NewFactor, code); err != nil {
			return err
		}
		u.Factor, u.NewFactor = u.NewFactor, nil
		return nil
	})
}

func (s *Server) stopFactor(ctx context.Context, by actor, code string) error {
	return s.changeFactor(ctx, by, "turn second factor off", func(u *garden.User) error {
		if u.Factor == nil {
			return failure{409, "you have no second factor"}
		}
		if err := s.checkFactor(u, u.Factor, code); err != nil {
			return err
		}
		u.Factor = nil
		return nil
	})
}
