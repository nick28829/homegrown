package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"time"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/pki"
)

// client calls the control plane.
type client struct{ http.Client }

func newClient(id *pki.Identity) *client {
	return &client{http.Client{Transport: &http.Transport{
		TLSClientConfig:       id.Client(),
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}}}
}

// apiError is an answer that asking another server would not change.
type apiError struct {
	code int
	text string
	need string
}

// SignedOut reports whether the garden does not accept a session any more.
func SignedOut(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.code == http.StatusUnauthorized
}

// Answer returns what the garden said to a request that failed, or false if it
// did not answer.
func Answer(err error) (code int, e garden.Error, ok bool) {
	var a *apiError
	if !errors.As(err, &a) {
		return 0, e, false
	}
	return a.code, garden.Error{Error: a.text, Need: a.need}, true
}

// NeedsCode reports whether signing in also needs the code of an app.
func NeedsCode(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.need == garden.NeedCode
}

func (e *apiError) Error() string { return e.text }

// call tries the servers one after another until one answers.
func (c *client) call(ctx context.Context, to []netip.AddrPort, method, path string, in, out any) error {
	if len(to) == 0 {
		return errors.New("no server of the control plane is known")
	}
	var all []error
	for _, addr := range to {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		err := request(ctx, &c.Client, "https://"+addr.String()+path, method, in, out)
		cancel()
		var final *apiError
		if err == nil || errors.As(err, &final) && final.code < 500 {
			return err
		}
		all = append(all, fmt.Errorf("%v: %w", addr.Addr(), err))
	}
	return errors.Join(all...)
}

func request(ctx context.Context, c *http.Client, url, method string, in, out any) error {
	return authorized(ctx, c, "", url, method, in, out)
}

func authorized(ctx context.Context, c *http.Client, secret, url, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if secret != "" {
		r.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := c.Do(r)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e garden.Error
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			e.Error = resp.Status
		}
		return &apiError{resp.StatusCode, e.Error, e.Need}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func equal(a, b garden.View) bool { return reflect.DeepEqual(a, b) }

// CallFrom sends a request to a garden from anywhere. An address with a name
// needs a public certificate, one with a number the garden's own.
func CallFrom(ctx context.Context, a garden.Access, method, path string, in, out any) error {
	var all []error
	for _, to := range a.Addresses {
		host, _, err := net.SplitHostPort(to)
		if err != nil {
			return err
		}
		t := &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
			TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
		}
		if _, err := netip.ParseAddr(host); err == nil {
			var root []byte
			t.TLSClientConfig = pki.JoinClient(a.Fingerprint, &root)
		}
		c := &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		err = authorized(ctx, c, a.Secret, "https://"+to+path, method, in, out)
		t.CloseIdleConnections()
		var final *apiError
		if err == nil || errors.As(err, &final) && final.code < 500 {
			return err
		}
		all = append(all, fmt.Errorf("%s: %w", to, err))
	}
	return errors.Join(all...)
}
