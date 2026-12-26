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
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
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
		return &apiError{resp.StatusCode, e.Error}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func equal(a, b garden.View) bool { return reflect.DeepEqual(a, b) }
