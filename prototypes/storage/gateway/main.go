// Prototype of the Homegrown S3 gateway. It moves a bucket from one RustFS
// deployment to another while clients keep using it. See the README.
package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"homegrown.tech/prototypes/storage/s3"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/zap"
)

type gateway struct {
	store    *store
	backends map[string]*s3.Client
	members  []string
	copyRate int // objects per second, 0 is unlimited

	// Each of these switches off a safety mechanism, to test the tester.
	unsafeOverwrite, unsafeNoTombstone, unsafeNoFreeze bool
}

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	env := os.Getenv
	etcd, err := clientv3.New(clientv3.Config{Endpoints: strings.Split(env("ETCD"), ","), DialTimeout: 2 * time.Second, Logger: zap.NewNop()})
	if err != nil {
		log.Fatal(err)
	}
	g := &gateway{
		store:             &store{etcd: etcd, self: env("SELF"), buckets: map[string]*bucket{}},
		backends:          map[string]*s3.Client{},
		members:           strings.Split(env("GATEWAYS"), ","),
		unsafeOverwrite:   env("UNSAFE") == "overwrite",
		unsafeNoTombstone: env("UNSAFE") == "notombstone",
		unsafeNoFreeze:    env("UNSAFE") == "nofreeze",
	}
	g.copyRate, _ = strconv.Atoi(env("COPY_RATE"))
	ctx := context.Background()
	for _, b := range strings.Fields(env("BACKENDS")) {
		name, hosts, _ := strings.Cut(b, "=")
		g.backends[name] = s3.New(name, strings.Split(hosts, ","), env("ACCESS"), env("SECRET"))
		g.backends[name].Watch(ctx)
	}
	var rev int64
	for {
		if rev, err = g.store.load(ctx); err == nil {
			break
		}
		log.Printf("waiting for etcd: %v", err)
		time.Sleep(500 * time.Millisecond)
	}
	go g.store.follow(ctx, rev)
	go g.runMover(ctx)
	go func() { log.Fatal(http.ListenAndServe(":9100", http.HandlerFunc(g.admin))) }()
	log.Print("READY")
	log.Fatal(http.ListenAndServe(":9000", g))
}

// admin starts moves and reports states: POST /move?bucket=b&to=pool, GET /state?bucket=b.
func (g *gateway) admin(w http.ResponseWriter, r *http.Request) {
	b := g.store.bucket(r.FormValue("bucket"))
	if b == nil {
		http.Error(w, "no such bucket", 404)
		return
	}
	b.mu.Lock()
	st, rev := b.st, b.rev
	b.mu.Unlock()
	if r.URL.Path == "/move" && r.Method == "POST" {
		to := r.FormValue("to")
		if st.Phase != Home || g.backends[to] == nil || to == st.At {
			http.Error(w, "cannot move now", 409)
			return
		}
		if _, err := g.store.set(r.Context(), b.name, State{Phase: Announce, At: st.At, To: to}, rev); err != nil {
			http.Error(w, err.Error(), 503)
			return
		}
	}
	_, _ = fmt.Fprintf(w, "%s %s\n", st.Phase, st.At)
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	if status >= 500 {
		log.Printf("ANSWER %d %s: %s", status, code, msg)
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_ = xml.NewEncoder(w).Encode(struct {
		XMLName       xml.Name `xml:"Error"`
		Code, Message string
	}{Code: code, Message: msg})
}

func busy(w http.ResponseWriter, err error) { fail(w, 503, "SlowDown", err.Error()) }

func noSuchKey(w http.ResponseWriter) {
	fail(w, 404, "NoSuchKey", "The specified key does not exist.")
}

// clean returns the client's headers without those the gateway handles. The
// source headers would let a client forge modification times.
func clean(in http.Header) http.Header {
	h := kept(in)
	for _, k := range []string{"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since", "Range", "Content-Md5", "X-Amz-Tagging", "X-Amz-Metadata-Directive", "X-Amz-Tagging-Directive"} {
		if v := in[k]; v != nil {
			h[k] = v
		}
	}
	if e := h.Get("Content-Encoding"); strings.Contains(e, "aws-chunked") {
		h.Del("Content-Encoding")
		if e = strings.Trim(strings.ReplaceAll(e, "aws-chunked", ""), ", "); e != "" {
			h.Set("Content-Encoding", e)
		}
	}
	return h
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	q := r.URL.Query()
	for k := range q {
		if strings.HasPrefix(k, "X-Amz-") {
			q.Del(k)
		}
	}
	b := g.store.bucket(name)
	switch {
	case name == "":
		fail(w, 501, "NotImplemented", "listing buckets is not supported")
	case key == "" && r.Method == "PUT" && len(q) == 0:
		g.createBucket(w, r, name)
	case b == nil:
		fail(w, 404, "NoSuchBucket", "The specified bucket does not exist")
	case key == "" && r.Method == "HEAD":
		w.WriteHeader(200)
	case key == "" && r.Method == "GET" && q.Has("location"):
		_, _ = io.WriteString(w, `<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></LocationConstraint>`)
	case key == "" && r.Method == "GET" && !q.Has("uploads") && !q.Has("versions") && q.Has("list-type"):
		g.list(w, r, b)
	case key == "" && r.Method == "POST" && q.Has("delete"):
		g.deleteMany(w, r, b)
	case key == "":
		fail(w, 501, "NotImplemented", "bucket operation is not supported")
	case r.Method == "POST" && q.Has("uploads"):
		g.startUpload(w, r, b, key)
	case q.Has("uploadId"):
		g.upload(w, r, b, key, q)
	case len(q) > 0 && !(r.Method == "GET" && onlyKeys(q, "response-content-type", "response-content-disposition", "partNumber", "x-id")) && !onlyKeys(q, "x-id"):
		fail(w, 501, "NotImplemented", "object operation is not supported")
	case r.Method == "GET" || r.Method == "HEAD":
		q.Del("x-id")
		g.read(w, r, b, key, q)
	case r.Method == "PUT" && r.Header.Get("X-Amz-Copy-Source") != "":
		g.serverCopy(w, r, b, key)
	case r.Method == "PUT":
		g.put(w, r, b, key)
	case r.Method == "DELETE":
		status, err := g.delete(r.Context(), b, key, clean(r.Header))
		if err != nil {
			busy(w, err)
		} else if status/100 != 2 {
			fail(w, status, "PreconditionFailed", "delete was refused")
		} else {
			w.WriteHeader(204)
		}
	default:
		fail(w, 501, "NotImplemented", "operation is not supported")
	}
}

func onlyKeys(q url.Values, allowed ...string) bool {
	n := 0
	for _, k := range allowed {
		if q.Has(k) {
			n++
		}
	}
	return n == len(q)
}

func (g *gateway) createBucket(w http.ResponseWriter, r *http.Request, name string) {
	if g.store.bucket(name) != nil {
		fail(w, 409, "BucketAlreadyOwnedByYou", "bucket exists")
		return
	}
	status, _, body, err := g.backends["single"].Call(r.Context(), s3.Request{Method: "PUT", Bucket: name})
	if err != nil || status != 200 && status != 409 {
		fail(w, 503, "SlowDown", fmt.Sprintf("create bucket: %d %v %.200s", status, err, body))
		return
	}
	rev, err := g.store.set(r.Context(), name, State{Phase: Home, At: "single"}, 0)
	if err != nil {
		busy(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := g.store.confirmed(ctx, name, rev, g.members); err != nil {
		busy(w, err)
		return
	}
	w.WriteHeader(200)
}

// answer passes a backend's response on. If the backend fails in the middle
// of an object, it continues from another server.
func answer(w http.ResponseWriter, r *http.Request, c *s3.Client, req s3.Request, resp *http.Response) {
	for k, v := range resp.Header {
		if k != "Connection" && k != "Transfer-Encoding" && k != "Date" && k != "Server" {
			w.Header()[k] = v
		}
	}
	w.WriteHeader(resp.StatusCode)
	n, err := io.Copy(w, resp.Body)
	_ = resp.Body.Close()
	if err == nil {
		return
	}
	log.Printf("BROKEN answer for %s/%s after %d of %d bytes: %v", req.Bucket, req.Key, n, resp.ContentLength, err)
	var start, end int64
	switch {
	case resp.StatusCode == 206:
		if _, e := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/", &start, &end); e != nil {
			panic(http.ErrAbortHandler)
		}
	case resp.StatusCode == 200 && resp.ContentLength > 0:
		end = resp.ContentLength - 1
	default:
		panic(http.ErrAbortHandler)
	}
	for try := 0; try < 5 && r.Context().Err() == nil; try++ {
		req.Header = http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", start+n, end)}, "If-Match": {resp.Header.Get("Etag")}}
		req.Query = nil
		more, e := c.Do(r.Context(), req)
		if e != nil {
			continue
		}
		if more.StatusCode != 206 {
			_ = more.Body.Close()
			break
		}
		m, e := io.Copy(w, more.Body)
		_ = more.Body.Close()
		n += m
		if e == nil {
			log.Printf("RESUMED %s/%s at byte %d", req.Bucket, req.Key, start+n-m)
			return
		}
	}
	panic(http.ErrAbortHandler)
}

func (g *gateway) read(w http.ResponseWriter, r *http.Request, b *bucket, key string, q url.Values) {
	st := b.state()
	req := s3.Request{Method: r.Method, Bucket: b.name, Key: key, Query: q, Header: clean(r.Header)}
	order := []string{st.target()}
	if st.readsBoth() {
		order = []string{st.To, st.At}
	}
	for i, name := range order {
		c := g.backends[name]
		resp, err := c.Do(r.Context(), req)
		if err != nil {
			busy(w, err)
			return
		}
		gone := isTombstone(resp.Header)
		if resp.StatusCode == 416 || resp.StatusCode == 412 {
			// These answers do not say which object they are about.
			status, h, _, err := c.Call(r.Context(), s3.Request{Method: "HEAD", Bucket: b.name, Key: key})
			if err != nil {
				_ = resp.Body.Close()
				busy(w, err)
				return
			}
			gone = status == 200 && isTombstone(h)
		}
		if gone {
			_ = resp.Body.Close()
			noSuchKey(w)
			return
		}
		if resp.StatusCode == 404 && i < len(order)-1 {
			_ = resp.Body.Close()
			continue
		}
		answer(w, r, c, req, resp)
		return
	}
}

// write sends a write to the backend that new writes go to. A leftover
// tombstone counts as a missing object for the client's conditions.
func (g *gateway) write(ctx context.Context, st State, req s3.Request) (int, http.Header, []byte, error) {
	c := g.backends[st.target()]
	match, none := req.Header.Get("If-Match"), req.Header.Get("If-None-Match")
	if match == "" && none == "" {
		return c.Call(ctx, req)
	}
	req.NoRetry = true
	if !st.atHome() {
		if err := g.shadow(ctx, st, req.Bucket, req.Key); err != nil {
			return 0, nil, nil, err
		}
	}
	if none != "*" {
		return c.Call(ctx, req)
	}
	// The sweep may remove a tombstone at any point in here.
	overTombstone := req
	overTombstone.Header = req.Header.Clone()
	overTombstone.Header.Del("If-None-Match")
	overTombstone.Header.Set("If-Match", tombstoneETag)
	refused := func(status int, body []byte) bool {
		return status == 412 || bytes.Contains(body, []byte("PreconditionFailed"))
	}
	state := func() (exists, buried bool, err error) {
		status, h, _, err := c.Call(ctx, s3.Request{Method: "HEAD", Bucket: req.Bucket, Key: req.Key})
		if err == nil && status != 200 && status != 404 {
			err = fmt.Errorf("HEAD: %d", status)
		}
		return status == 200 && !isTombstone(h), status == 200 && isTombstone(h), err
	}
	if req.Stream != nil {
		_, buried, err := state()
		if err != nil {
			return 0, nil, nil, err
		}
		if buried {
			req = overTombstone
		}
		status, h, body, err := c.Call(ctx, req)
		if err == nil && refused(status, body) {
			if exists, _, e := state(); e != nil || !exists {
				return 0, nil, nil, errFrozen
			}
		}
		return status, h, body, err
	}
	for range 5 {
		status, h, body, err := c.Call(ctx, req)
		if err != nil || !refused(status, body) {
			return status, h, body, err
		}
		exists, buried, err := state()
		if err != nil {
			return 0, nil, nil, err
		}
		if exists {
			return status, h, body, nil
		}
		if buried {
			status, h, body, err = c.Call(ctx, overTombstone)
			if err != nil || !refused(status, body) && status != 404 {
				return status, h, body, err
			}
		}
	}
	return 0, nil, nil, errFrozen
}

func reply(w http.ResponseWriter, status int, h http.Header, body []byte, err error) {
	if err != nil {
		busy(w, err)
		return
	}
	for _, k := range []string{"Etag", "Content-Type", "Last-Modified"} {
		if v := h[k]; v != nil {
			w.Header()[k] = v
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (g *gateway) put(w http.ResponseWriter, r *http.Request, b *bucket, key string) {
	src, size, err := body(r)
	if err != nil {
		fail(w, 411, "MissingContentLength", err.Error())
		return
	}
	req := s3.Request{Method: "PUT", Bucket: b.name, Key: key, Header: clean(r.Header)}
	if size <= buffered {
		req.Body = make([]byte, size)
		if _, err := io.ReadFull(src, req.Body); err != nil {
			fail(w, 400, "IncompleteBody", err.Error())
			return
		}
		st, done, err := b.begin()
		if err != nil {
			busy(w, err)
			return
		}
		defer done()
		status, h, body, err := g.write(r.Context(), st, req)
		reply(w, status, h, body, err)
		return
	}

	st, end, err := b.beginLate()
	if err != nil {
		busy(w, err)
		return
	}
	defer end()
	req.Stream, req.Size = src, size
	if !st.atHome() {
		status, h, body, err := g.write(r.Context(), st, req)
		reply(w, status, h, body, err)
		return
	}
	// The move may start while the body is still arriving. Then the object is
	// finished on the old backend and copied before the client gets an answer.
	var late *State
	var mu sync.Mutex
	release, finished := func() {}, false
	req.Stream = &gated{r: src, left: size, gate: func() error {
		now, done, err := b.begin()
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		if finished { // the backend has already failed
			done()
			return io.ErrClosedPipe
		}
		release = done
		if now.atHome() {
			return nil
		}
		if req.Header.Get("If-None-Match") != "" || req.Header.Get("If-Match") != "" {
			return errFrozen
		}
		late = &now
		return g.shadow(r.Context(), now, b.name, key)
	}}
	status, h, body, err := g.backends[st.At].Call(r.Context(), req)
	mu.Lock()
	defer mu.Unlock()
	finished = true
	defer release()
	if err == nil && status == 200 && late != nil {
		log.Printf("LATE upload of %s/%s", b.name, key)
		_, err = g.copyObject(r.Context(), *late, b.name, key, true)
	}
	reply(w, status, h, body, err)
}

func (g *gateway) delete(ctx context.Context, b *bucket, key string, h http.Header) (int, error) {
	st, done, err := b.begin()
	if err != nil {
		return 0, err
	}
	defer done()
	cond := http.Header{}
	if v := h.Get("If-Match"); v != "" {
		cond.Set("If-Match", v)
	}
	req := s3.Request{Method: "DELETE", Bucket: b.name, Key: key, Header: cond, NoRetry: true}
	if st.atHome() || g.unsafeNoTombstone {
		c := g.backends[st.target()]
		status, _, body, err := c.Call(ctx, req)
		if err == nil && status < 500 {
			return status, nil
		}
		// While a server is missing, RustFS refuses to delete a key that was
		// deleted before. S3 clients expect success.
		if s, _, _, e := c.Call(ctx, s3.Request{Method: "HEAD", Bucket: b.name, Key: key}); e == nil && s == 404 {
			return 204, nil
		}
		if len(cond) == 0 {
			req.NoRetry = false
			status, _, body, err = c.Call(ctx, req)
		}
		if err == nil && status >= 500 {
			err = fmt.Errorf("delete: %d %.200s", status, body)
		}
		return status, err
	}
	req.NoRetry = len(cond) > 0
	req.Method, req.Body = "PUT", tombstone
	if len(cond) > 0 {
		if err := g.shadow(ctx, st, b.name, key); err != nil {
			return 0, err
		}
	}
	status, _, body, err := g.backends[st.To].Call(ctx, req)
	if err == nil && status >= 500 {
		err = fmt.Errorf("delete: %d %.200s", status, body)
	}
	return status, err
}

func (g *gateway) deleteMany(w http.ResponseWriter, r *http.Request, b *bucket) {
	src, size, err := body(r)
	var in struct{ Object []struct{ Key string } }
	if err == nil && size < 4<<20 {
		err = xml.NewDecoder(io.LimitReader(src, size)).Decode(&in)
	}
	if err != nil {
		fail(w, 400, "MalformedXML", err.Error())
		return
	}
	type failure struct{ Key, Code, Message string }
	var out struct {
		XMLName xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ DeleteResult"`
		Deleted []struct{ Key string }
		Error   []failure
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, o := range in.Object {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			status, err := g.delete(r.Context(), b, o.Key, nil)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || status/100 != 2 {
				out.Error = append(out.Error, failure{o.Key, "SlowDown", fmt.Sprint(status, err)})
			} else {
				out.Deleted = append(out.Deleted, struct{ Key string }{o.Key})
			}
		}()
	}
	wg.Wait()
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(out)
}

// serverCopy handles CopyObject. During a move both objects are on the new
// backend afterwards, so the copy never depends on the old one.
func (g *gateway) serverCopy(w http.ResponseWriter, r *http.Request, b *bucket, key string) {
	src, err := url.PathUnescape(strings.TrimPrefix(r.Header.Get("X-Amz-Copy-Source"), "/"))
	from, fromKey, _ := strings.Cut(src, "/")
	if err != nil || from != b.name {
		fail(w, 501, "NotImplemented", "copying between buckets is not supported")
		return
	}
	st, done, err := b.begin()
	if err != nil {
		busy(w, err)
		return
	}
	defer done()
	if !st.atHome() {
		if err := g.shadow(r.Context(), st, b.name, fromKey); err != nil {
			busy(w, err)
			return
		}
	}
	c := g.backends[st.target()]
	status, head, _, err := c.Call(r.Context(), s3.Request{Method: "HEAD", Bucket: b.name, Key: fromKey})
	if err != nil {
		busy(w, err)
		return
	}
	if status == 404 || isTombstone(head) {
		noSuchKey(w)
		return
	}
	h := clean(r.Header)
	h.Set("X-Amz-Copy-Source", r.Header.Get("X-Amz-Copy-Source"))
	h.Set("X-Amz-Copy-Source-If-Match", head.Get("Etag"))
	status, rh, body, err := c.Call(r.Context(), s3.Request{Method: "PUT", Bucket: b.name, Key: key, Header: h, Timeout: time.Minute})
	reply(w, status, rh, body, err)
}

var uploadID = regexp.MustCompile(`<UploadId>([^<]*)</UploadId>`)

func (g *gateway) startUpload(w http.ResponseWriter, r *http.Request, b *bucket, key string) {
	st, done, err := b.begin()
	if err != nil {
		busy(w, err)
		return
	}
	defer done()
	c := g.backends[st.target()]
	status, h, body, err := c.Call(r.Context(), s3.Request{Method: "POST", Bucket: b.name, Key: key, Query: url.Values{"uploads": {""}}, Header: clean(r.Header)})
	// The ID says which backend has the parts.
	reply(w, status, h, uploadID.ReplaceAll(body, []byte("<UploadId>"+c.Name+".$1</UploadId>")), err)
}

func (g *gateway) upload(w http.ResponseWriter, r *http.Request, b *bucket, key string, q url.Values) {
	name, id, _ := strings.Cut(q.Get("uploadId"), ".")
	st, end, err := b.beginLate()
	if err != nil {
		busy(w, err)
		return
	}
	defer end()
	c := g.backends[name]
	if c == nil || name != st.target() && (name != st.At || st.Phase == Settle) {
		fail(w, 404, "NoSuchUpload", "The specified upload does not exist.")
		return
	}
	q.Set("uploadId", id)
	q.Del("x-id")
	req := s3.Request{Method: r.Method, Bucket: b.name, Key: key, Query: q, Header: clean(r.Header), Timeout: 30 * time.Second}
	if r.Header.Get("X-Amz-Copy-Source") != "" {
		fail(w, 501, "NotImplemented", "UploadPartCopy is not supported")
		return
	}
	if r.Method == "GET" || r.Method == "DELETE" {
		status, h, body, err := c.Call(r.Context(), req)
		reply(w, status, h, uploadID.ReplaceAll(body, []byte("<UploadId>"+name+".$1</UploadId>")), err)
		return
	}
	src, size, err := body(r)
	if err != nil {
		fail(w, 411, "MissingContentLength", err.Error())
		return
	}
	if size > buffered && r.Method == "PUT" {
		req.Stream, req.Size = src, size
	} else {
		req.Body = make([]byte, size)
		if _, err := io.ReadFull(src, req.Body); err != nil {
			fail(w, 400, "IncompleteBody", err.Error())
			return
		}
	}
	if r.Method == "PUT" {
		status, h, body, err := c.Call(r.Context(), req)
		reply(w, status, h, body, err)
		return
	}
	g.complete(w, r, b, c, req)
}

// complete finishes a multipart upload.
func (g *gateway) complete(w http.ResponseWriter, r *http.Request, b *bucket, c *s3.Client, req s3.Request) {
	st, done, err := b.begin()
	if err != nil {
		busy(w, err)
		return
	}
	defer done()
	req.NoRetry, req.Timeout = true, time.Minute
	ctx := r.Context()
	late := !st.atHome() && c.Name == st.At
	conditional := req.Header.Get("If-Match") != "" || req.Header.Get("If-None-Match") != ""
	if late {
		if conditional {
			busy(w, errors.New("conditional upload crosses a move"))
			return
		}
		if err := g.shadow(ctx, st, b.name, req.Key); err != nil {
			busy(w, err)
			return
		}
	}
	var status int
	var h http.Header
	var body []byte
	if late {
		status, h, body, err = c.Call(ctx, req)
	} else {
		status, h, body, err = g.write(ctx, st, req)
	}
	if !conditional && (err != nil || status >= 500 || status == 404) {
		// Perhaps the upload was completed, but the answer got lost.
		etag := expectedETag(req.Body)
		s, hh, _, e := c.Call(ctx, s3.Request{Method: "HEAD", Bucket: b.name, Key: req.Key})
		if e == nil && s == 200 && hh.Get("Etag") == etag {
			status, err = 200, nil
			h = http.Header{"Content-Type": {"application/xml"}}
			body = []byte(`<CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Bucket>` + b.name + `</Bucket><ETag>` + etag + `</ETag></CompleteMultipartUploadResult>`)
		}
	}
	if late && err == nil && status == 200 && !bytes.Contains(body, []byte("<Error>")) {
		log.Printf("LATE completion of %s/%s", b.name, req.Key)
		_, err = g.copyObject(ctx, st, b.name, req.Key, true)
	}
	reply(w, status, h, body, err)
}

func expectedETag(doc []byte) string {
	var in struct{ Part []completedPart }
	if xml.Unmarshal(doc, &in) != nil {
		return ""
	}
	all := md5.New()
	for _, p := range in.Part {
		sum, _ := hex.DecodeString(strings.Trim(p.ETag, `"`))
		all.Write(sum)
	}
	return fmt.Sprintf(`"%x-%d"`, all.Sum(nil), len(in.Part))
}
