package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"homegrown.tech/prototypes/storage/s3"
)

// fake holds one object and evaluates conditions as RustFS does.
type fake struct {
	content []byte
	calls   int
	before  func(call int) // runs before each call
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls++
	if f.before != nil {
		f.before(f.calls)
	}
	body, _ := io.ReadAll(r.Body)
	etag := s3.MD5(f.content)
	switch {
	case r.Method == "HEAD" && f.content == nil:
		w.WriteHeader(404)
	case r.Method == "HEAD":
		w.Header().Set("Etag", etag)
	case r.Header.Get("If-None-Match") == "*" && f.content != nil,
		r.Header.Get("If-Match") != "" && (f.content == nil || r.Header.Get("If-Match") != etag):
		w.WriteHeader(412)
	default:
		f.content = body
	}
}

// A create must succeed when only a tombstone is in its way, also while the
// sweep removes that tombstone.
func TestCreateOverTombstone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content []byte
		sweep   int // the tombstone disappears before this call
		want    int
	}{
		{"absent", nil, 0, 200},
		{"tombstone", tombstone, 0, 200},
		{"swept before HEAD", tombstone, 2, 200},
		{"swept before second PUT", tombstone, 3, 200},
		{"real object", []byte("x"), 0, 412},
	} {
		for _, stream := range []bool{false, true} {
			f := &fake{content: tc.content}
			f.before = func(call int) {
				if call == tc.sweep {
					f.content = nil
				}
			}
			srv := httptest.NewServer(f)
			g := &gateway{backends: map[string]*s3.Client{"pool": s3.New("pool", []string{strings.TrimPrefix(srv.URL, "http://")}, "a", "b")}}
			req := s3.Request{Method: "PUT", Bucket: "b", Key: "k", Header: http.Header{"If-None-Match": {"*"}}}
			if stream {
				req.Stream, req.Size = bytes.NewReader([]byte("new")), 3
			} else {
				req.Body = []byte("new")
			}
			status, _, _, err := g.write(context.Background(), State{Phase: Sweep, At: "pool"}, req)
			// A stream cannot be repeated, so the client may be told to try again.
			ok := err == nil && status == tc.want || stream && tc.sweep > 0 && err != nil
			if !ok {
				t.Errorf("%s, stream %v: got %d %v, want %d", tc.name, stream, status, err, tc.want)
			}
			if tc.want == 200 && err == nil && string(f.content) != "new" {
				t.Errorf("%s, stream %v: holds %q", tc.name, stream, f.content)
			}
			srv.Close()
		}
	}
}
