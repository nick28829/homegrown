// Package s3 is a small signed HTTP client for S3 servers. Unlike an SDK it
// passes headers and error responses through untouched, which a gateway needs.
package s3

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/minio/minio-go/v7/pkg/s3utils"
	"github.com/minio/minio-go/v7/pkg/signer"
)

// Client talks to one S3 deployment through any of its servers.
type Client struct {
	Name           string
	Hosts          []string
	Access, Secret string
	HTTP           *http.Client
	first          atomic.Uint32 // the server that answered last
}

func New(name string, hosts []string, access, secret string) *Client {
	return &Client{Name: name, Hosts: hosts, Access: access, Secret: secret, HTTP: &http.Client{
		Transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: time.Second}).DialContext,
			ResponseHeaderTimeout: 15 * time.Second,
			MaxIdleConnsPerHost:   64,
			IdleConnTimeout:       30 * time.Second,
			DisableCompression:    true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Request describes one S3 call. Body and Stream are alternatives: only Body
// can be sent again to another server.
type Request struct {
	Method, Bucket, Key string
	Query               url.Values
	Header              http.Header
	Body                []byte
	Stream              io.Reader
	Size                int64 // of Stream
}

func path(bucket, key string) string {
	p := "/" + bucket
	if key != "" {
		p += "/" + key
	}
	return p
}

// Once sends the request to one server.
func (c *Client) Once(ctx context.Context, host string, r Request) (*http.Response, error) {
	u := &url.URL{Scheme: "http", Host: host, Path: path(r.Bucket, r.Key), RawQuery: s3utils.QueryEncode(r.Query)}
	u.RawPath = s3utils.EncodePath(u.Path)
	var body io.Reader
	size := r.Size
	if r.Stream != nil {
		body = io.NopCloser(r.Stream)
	} else if r.Body != nil {
		body, size = bytes.NewReader(r.Body), int64(len(r.Body))
	}
	if size == 0 {
		body = nil
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	for k, v := range r.Header {
		req.Header[k] = v
	}
	req.ContentLength = size
	if r.Body != nil && req.Header.Get("Content-Md5") == "" {
		sum := md5.Sum(r.Body)
		req.Header.Set("Content-Md5", base64.StdEncoding.EncodeToString(sum[:]))
	}
	req.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
	return c.HTTP.Do(signer.SignV4(*req, c.Access, c.Secret, "", "us-east-1"))
}

// Do sends the request, moving on to the next server if one does not answer
// or reports a server error. Streams are sent only once.
func (c *Client) Do(ctx context.Context, r Request) (*http.Response, error) {
	first := c.first.Load()
	for i := 0; ; i++ {
		n := (first + uint32(i)) % uint32(len(c.Hosts))
		resp, err := c.Once(ctx, c.Hosts[n], r)
		if err == nil && resp.StatusCode < 500 {
			c.first.Store(n)
			return resp, nil
		}
		if err != nil || resp.StatusCode == 503 {
			c.first.CompareAndSwap(n, (n+1)%uint32(len(c.Hosts)))
		}
		if r.Stream != nil || ctx.Err() != nil || i >= 2*len(c.Hosts)-1 {
			return resp, err
		}
		if err == nil {
			drop(resp)
		}
		if i >= len(c.Hosts)-1 {
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func drop(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
}

// Call sends the request and reads the whole answer.
func (c *Client) Call(ctx context.Context, r Request) (status int, header http.Header, body []byte, err error) {
	resp, err := c.Do(ctx, r)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s: %s %s/%s: %w", c.Name, r.Method, r.Bucket, r.Key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err = io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body, err
}

// MD5 returns the ETag of a single-part object with this content.
func MD5(b []byte) string {
	sum := md5.Sum(b)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}
