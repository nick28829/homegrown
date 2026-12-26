// Tester for the storage prototype.
//
// It uses a bucket through both gateways with an ordinary S3 client while the
// bucket moves to another RustFS deployment and faults are injected. It knows
// what every key may contain and reports any answer that contradicts that.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

var (
	cluster = flag.Int("cluster", 1, "")
	only    = flag.String("only", "", "run only scenarios containing this text")
	of      = flag.Int("of", 1, "number of clusters that share the scenarios")
	objects = flag.Int("objects", 500, "objects in the bucket before the move")
	rounds  = flag.Int("rounds", 1, "")
	favor   = flag.String("favor", "", "do more of one operation: create or copy")
	seed    = flag.Uint64("seed", 1, "")
	ctx     = context.Background()
)

func docker(args ...string) {
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		log.Printf("docker %v: %v %s", args, err, out)
	}
}
func box(n string) string { return fmt.Sprintf("s3-proto%d-%s-1", *cluster, n) }
func kill(n string)       { docker("kill", box(n)) }
func start(n string)      { docker("start", box(n)) }
func pause(n string)      { docker("pause", box(n)) }
func unpause(n string)    { docker("unpause", box(n)) }
func cut(n string) {
	docker("network", "disconnect", fmt.Sprintf("s3-proto%d_control", *cluster), box(n))
}
func join(n string) {
	docker("network", "connect", fmt.Sprintf("s3-proto%d_control", *cluster), box(n))
}
func sec(f float64) { time.Sleep(time.Duration(f * float64(time.Second))) }

// A scenario runs its fault while the bucket moves. before runs first.
type scenario struct {
	name   string
	before func()
	during func()
	after  func()
}

var scenarios = []scenario{
	{name: "no fault"},
	{name: "kill gateways one after the other", during: func() {
		kill("g1")
		sec(3)
		start("g1")
		sec(3)
		kill("g2")
		sec(3)
		start("g2")
	}},
	{name: "kill both gateways", during: func() { kill("g1"); kill("g2"); sec(1); start("g1"); start("g2") }},
	{name: "freeze each gateway", during: func() {
		pause("g1")
		sec(7)
		unpause("g1")
		sec(1)
		pause("g2")
		sec(7)
		unpause("g2")
	}},
	{name: "gateway frozen when the move starts", before: func() { pause("g1") }, during: func() { sec(5); unpause("g1") }},
	{name: "gateway cut off from etcd when the move starts", before: func() { cut("g2") }, during: func() { sec(6); join("g2") }},
	{name: "kill one pool server", during: func() { kill("t2"); sec(6); start("t2") }},
	{name: "pool server missing during the whole move", before: func() { kill("t3") }, after: func() { start("t3") }},
	{name: "freeze one pool server", during: func() { pause("t1"); sec(8); unpause("t1") }},
	{name: "restart pool servers one by one", during: func() {
		for _, n := range []string{"t1", "t2", "t3"} {
			docker("restart", "-t", "2", box(n))
			sec(4)
		}
	}},
	{name: "restart the old server", during: func() { docker("restart", "-t", "2", box("single")) }},
	{name: "freeze the old server", during: func() { pause("single"); sec(5); unpause("single") }},
	{name: "kill etcd", during: func() { kill("etcd"); sec(7); start("etcd") }},
	{name: "freeze etcd when the move starts", before: func() { go func() { sec(0.15); pause("etcd"); sec(6); unpause("etcd") }() }},
	{name: "kill a gateway and a pool server together", during: func() { kill("g2"); kill("t1"); sec(5); start("t1"); start("g2") }},
}

// client is an S3 client that prefers one gateway and uses the other one if
// it cannot connect, as a client with two DNS addresses does.
func client(prefer int) *minio.Client {
	port := func(i int) string { return fmt.Sprintf("127.0.0.1:2%d00%d", *cluster, 1+i%2) }
	d := net.Dialer{Timeout: time.Second}
	c, err := minio.New(port(prefer), &minio.Options{
		Creds: credentials.NewStaticV4("client", "client-secret", ""), Region: "us-east-1",
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 32, DisableCompression: true, ResponseHeaderTimeout: 20 * time.Second,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := d.DialContext(ctx, network, addr)
				if err != nil {
					c, err = d.DialContext(ctx, network, port(prefer+1))
				}
				return c, err
			},
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	return c
}

// history knows what one key may contain. Only one worker writes to a key.
type history struct {
	mu       sync.Mutex
	key      string
	possible []string // "" is absent; more than one after a failed write
	version  int      // of the last write that was started
	acked    int      // of the last write that was confirmed
	gone     bool     // whether that write was a delete
}

type run struct {
	name    string
	bucket  string
	clients [2]*minio.Client
	rng     *rand.Rand

	ops, errs, bad atomic.Int64
	broken         atomic.Int64 // downloads that ended early
	mu             sync.Mutex
	slowest        time.Duration
	slowOp         string
	errText        map[string]int
	stop           chan struct{}
}

func (r *run) violation(format string, args ...any) {
	if r.bad.Add(1) <= 15 {
		log.Printf("  VIOLATION "+format, args...)
	}
}

func code(err error) string { return minio.ToErrorResponse(err).Code }

// timed counts an operation, how long the client waited and whether it failed.
func (r *run) timed(op string, f func() error) error {
	t := time.Now()
	err := f()
	d := time.Since(t)
	r.ops.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if d > r.slowest {
		r.slowest, r.slowOp = d, op
	}
	if c := code(err); err != nil && c != "NoSuchKey" && c != "PreconditionFailed" {
		r.errs.Add(1)
		r.errText[fmt.Sprintf("%s: %.90s", op, err)]++
	}
	return err
}

func value(key string, version, size int) string {
	v := fmt.Sprintf("%s|%d|", key, version)
	if size > len(v) {
		v += strings.Repeat(string(rune('a'+version%26)), size-len(v))
	}
	return v
}

func short(s string) string {
	if s == "" {
		return "absent"
	}
	return fmt.Sprintf("%.40s (%d bytes)", s, len(s))
}

func shorts(l []string) (out []string) {
	for _, s := range l {
		out = append(out, short(s))
	}
	return out
}

// get returns "" for a missing key.
func (r *run) get(c *minio.Client, key string) (v string, info minio.ObjectInfo, err error) {
	return r.getAgain(c, key, 0)
}

func (r *run) getAgain(c *minio.Client, key string, retry int) (v string, info minio.ObjectInfo, err error) {
	complete := false
	err = r.timed("get", func() error {
		o, err := c.GetObject(ctx, r.bucket, key, minio.GetObjectOptions{})
		if err != nil {
			return err
		}
		defer func() { _ = o.Close() }()
		b, err := io.ReadAll(o)
		if errors.Is(err, io.ErrUnexpectedEOF) {
			// RustFS breaks downloads of multipart objects when they are
			// replaced (see probe/faults), and so does killing a gateway.
			r.broken.Add(1)
			return nil
		}
		if err != nil {
			return err
		}
		info, err = o.Stat()
		v = string(b)
		complete = true
		return err
	})
	if err == nil && !complete {
		if retry < 3 {
			return r.getAgain(c, key, retry+1)
		}
		err = io.ErrUnexpectedEOF
	}
	if code(err) == "NoSuchKey" {
		return "", info, nil
	}
	return v, info, err
}

// slow is a body that arrives over a slow connection.
type slow struct {
	*bytes.Reader
	perSecond int
}

func (s slow) Read(p []byte) (int, error) {
	p = p[:min(len(p), s.perSecond/20)]
	time.Sleep(50 * time.Millisecond)
	return s.Reader.Read(p)
}

var star = func() minio.PutObjectOptions {
	o := minio.PutObjectOptions{}
	o.SetMatchETagExcept("*")
	return o
}()

// worker owns some keys and checks every answer about them.
func (r *run) worker(rng *rand.Rand, keys []*history) {
	for {
		select {
		case <-r.stop:
			return
		default:
		}
		h := keys[rng.IntN(len(keys))]
		c := r.clients[rng.IntN(2)]
		h.mu.Lock()
		old := slices.Clone(h.possible)
		h.mu.Unlock()
		n := h.version + 1 // only this worker changes it
		// write records an attempt to store v ("" deletes).
		write := func(op, v string, f func() error) error {
			h.mu.Lock()
			h.possible, h.version = append(slices.Clone(old), v), n
			h.mu.Unlock()
			err := r.timed(op, f)
			h.mu.Lock()
			defer h.mu.Unlock()
			if err == nil {
				h.possible, h.acked, h.gone = []string{v}, h.version, v == ""
			}
			return err
		}
		size := 50 + rng.IntN(3000)
		put := func(op string, v string, body io.Reader, o minio.PutObjectOptions) error {
			return write(op, v, func() error {
				_, err := c.PutObject(ctx, r.bucket, h.key, body, int64(len(v)), o)
				return err
			})
		}
		p := rng.IntN(100)
		if rng.IntN(2) == 0 {
			switch *favor {
			case "create":
				p = []int{30, 50}[rng.IntN(2)] // delete or create
			case "copy":
				p = 58
			}
		}
		switch {
		case p < 30:
			v := value(h.key, n, size)
			_ = put("put", v, strings.NewReader(v), minio.PutObjectOptions{})
		case p < 45:
			_ = write("delete", "", func() error { return c.RemoveObject(ctx, r.bucket, h.key, minio.RemoveObjectOptions{}) })
		case p < 48: // multipart
			v := value(h.key, n, 11<<20)
			_ = put("multipart", v, strings.NewReader(v), minio.PutObjectOptions{PartSize: 5 << 20})
		case p < 50: // streamed through the gateway, slowly
			v := value(h.key, n, 17<<20)
			_ = put("slow put", v, slow{bytes.NewReader([]byte(v)), 8 << 20}, minio.PutObjectOptions{DisableMultipart: true})
		case p < 58: // create only if absent
			v := value(h.key, n, size)
			err := put("create", v, strings.NewReader(v), star)
			present := !slices.Contains(old, "")
			if err == nil && present {
				r.violation("%s: create succeeded although it held %v", h.key, shorts(old))
			}
			if code(err) == "PreconditionFailed" {
				if len(old) == 1 && old[0] == "" {
					// Allowed only if a lost answer made the client repeat it.
					if got, _, e := r.get(c, h.key); e == nil && got != v {
						r.violation("%s: create refused although it was absent; holds %s", h.key, short(got))
					}
				} else if present {
					h.mu.Lock()
					h.possible = old
					h.mu.Unlock()
				}
			}
		case p < 64: // server-side copy from another key of this worker
			from := keys[rng.IntN(len(keys))]
			if from == h || len(from.possible) != 1 {
				continue
			}
			v := from.possible[0]
			if v == "" {
				err := r.timed("copy", func() error {
					_, err := c.CopyObject(ctx, minio.CopyDestOptions{Bucket: r.bucket, Object: h.key}, minio.CopySrcOptions{Bucket: r.bucket, Object: from.key})
					return err
				})
				if err == nil {
					r.violation("%s: copied from deleted %s", h.key, from.key)
				}
				continue
			}
			if strings.HasPrefix(v, h.key+"|") {
				continue // old content copied back would look outdated to readers
			}
			_ = write("copy", v, func() error {
				_, err := c.CopyObject(ctx, minio.CopyDestOptions{Bucket: r.bucket, Object: h.key}, minio.CopySrcOptions{Bucket: r.bucket, Object: from.key})
				return err
			})
		case p < 70:
			r.checkList(c, keys)
		default:
			got, _, err := r.get(c, h.key)
			if err == nil && !slices.Contains(old, got) {
				r.violation("%s: read %s, expected %v", h.key, short(got), shorts(old))
			}
		}
		time.Sleep(time.Duration(rng.IntN(15)) * time.Millisecond)
	}
}

// checkList compares a listing with what its worker knows. All keys have the
// form own/<worker>/<directory>/<name>.
func (r *run) checkList(c *minio.Client, keys []*history) {
	base := keys[0].key[:strings.LastIndex(keys[0].key[:strings.LastIndex(keys[0].key, "/")], "/")+1]
	deep := map[string]bool{}
	dirs := map[string]bool{}
	for _, rec := range []bool{true, false} {
		err := r.timed("list", func() error {
			for o := range c.ListObjects(ctx, r.bucket, minio.ListObjectsOptions{Prefix: base, Recursive: rec, MaxKeys: 7}) {
				if o.Err != nil {
					return o.Err
				}
				if rec {
					deep[o.Key] = true
				} else {
					dirs[o.Key] = true
				}
			}
			return nil
		})
		if err != nil {
			return
		}
	}
	must, may := map[string]bool{}, map[string]bool{}
	for _, h := range keys {
		present, absent := !slices.Contains(h.possible, ""), len(h.possible) == 1 && h.possible[0] == ""
		if present && !deep[h.key] {
			r.violation("list misses %s", h.key)
		}
		if absent && deep[h.key] {
			r.violation("list shows deleted %s", h.key)
		}
		d := h.key[:strings.LastIndex(h.key, "/")+1]
		must[d] = must[d] || present
		may[d] = may[d] || !absent
	}
	for d := range may {
		if must[d] && !dirs[d] || !may[d] && dirs[d] {
			r.violation("list of directories: %s shown=%v, has objects=%v", d, dirs[d], may[d])
		}
	}
}

// reader checks that nobody ever sees a version older than one confirmed
// before the read began.
func (r *run) reader(rng *rand.Rand, all []*history) {
	for {
		select {
		case <-r.stop:
			return
		default:
		}
		h := all[rng.IntN(len(all))]
		h.mu.Lock()
		floor, gone, settled := h.acked, h.gone, len(h.possible) == 1
		h.mu.Unlock()
		got, _, err := r.get(r.clients[rng.IntN(2)], h.key)
		if err == nil && settled {
			h.mu.Lock()
			newer := h.version > floor
			h.mu.Unlock()
			var v int
			k, rest, _ := strings.Cut(got, "|")
			_, _ = fmt.Sscanf(rest, "%d|", &v)
			if got == "" && !gone && !newer {
				r.violation("reader: %s is absent, but version %d was confirmed", h.key, floor)
			}
			if got != "" && k == h.key && (v < floor || v == floor && gone) {
				r.violation("reader: %s has version %d after %d was confirmed (deleted: %v)", h.key, v, floor, gone)
			}
		}
		time.Sleep(time.Duration(rng.IntN(10)) * time.Millisecond)
	}
}

// contest lets several clients create the same key. At most one may win.
func (r *run) contest(existing []string) {
	for i := 0; ; i++ {
		select {
		case <-r.stop:
			return
		default:
		}
		key, preset := fmt.Sprintf("contest/new-%d", i), false
		if i%3 == 0 && i/3 < len(existing) {
			key, preset = existing[i/3], true // was there before the move
		}
		var wins atomic.Int32
		var winner atomic.Value
		var clean atomic.Bool
		clean.Store(true)
		var wg sync.WaitGroup
		for w := range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				v := fmt.Sprintf("contestant %d", w)
				err := r.timed("contest", func() error {
					_, err := r.clients[w%2].PutObject(ctx, r.bucket, key, strings.NewReader(v), int64(len(v)), star)
					return err
				})
				if err == nil {
					wins.Add(1)
					winner.Store(v)
				} else if code(err) != "PreconditionFailed" {
					clean.Store(false)
				}
			}()
		}
		wg.Wait()
		if n := wins.Load(); n > 1 || preset && n > 0 {
			r.violation("%s: %d clients created it (existed before: %v)", key, n, preset)
		} else if n == 1 {
			if got, _, err := r.get(r.clients[i%2], key); err == nil && got != winner.Load() {
				r.violation("%s: holds %q, but %q won", key, got, winner.Load())
			}
		}
		time.Sleep(60 * time.Millisecond)
	}
}

func (r *run) admin(gw int, method, path string) (string, error) {
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:2%d01%d%s", *cluster, 1+gw, path), nil)
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != 200 {
		err = errors.New(string(b))
	}
	return strings.TrimSpace(string(b)), err
}

func must(what string, err error) {
	if err != nil {
		log.Fatalf("setup: %s: %v", what, err)
	}
}

func (r *run) list(c *minio.Client) (map[string]minio.ObjectInfo, error) {
	m := map[string]minio.ObjectInfo{}
	for o := range c.ListObjects(ctx, r.bucket, minio.ListObjectsOptions{Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		m[o.Key] = o
	}
	return m, nil
}

// each runs f for every item with some parallelism.
func each[T any](items []T, f func(T)) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func() { defer wg.Done(); defer func() { <-sem }(); f(it) }()
	}
	wg.Wait()
}

type fixed struct {
	key  string
	v    string
	opt  minio.PutObjectOptions
	info minio.ObjectInfo
}

func (r *run) execute(s scenario) bool {
	begin := time.Now()
	r.clients = [2]*minio.Client{client(0), client(1)}
	must("create bucket", r.clients[0].MakeBucket(ctx, r.bucket, minio.MakeBucketOptions{}))

	// Objects that nobody changes. They must look the same afterwards.
	var still []*fixed
	for i := range *objects {
		f := &fixed{key: fmt.Sprintf("still/%d/%d", i%20, i), v: value("still", i, 20+r.rng.IntN(2000))}
		switch {
		case i < 3:
			f.v, f.opt.PartSize = value("still", i, (11+i)<<20), 5<<20
		case i == 3:
			f.v, f.opt.DisableMultipart = value("still", i, 18<<20), true
		case i == 4:
			f.key = "still/odd ü+&=%20?#'\"<x>/né w~*().txt"
		case i == 5:
			f.v = ""
		case i%10 == 6:
			f.opt = minio.PutObjectOptions{ContentType: "text/x-test", CacheControl: "max-age=5", ContentEncoding: "x-none", UserMetadata: map[string]string{"Owner": "a b"}, UserTags: map[string]string{"team": "a b+c=d"}}
		}
		still = append(still, f)
	}
	var contested []string
	for i := range 40 {
		contested = append(contested, fmt.Sprintf("contest/old-%d", i))
	}
	each(still, func(f *fixed) {
		_, err := r.clients[0].PutObject(ctx, r.bucket, f.key, strings.NewReader(f.v), int64(len(f.v)), f.opt)
		must("put "+f.key, err)
	})
	each(contested, func(k string) {
		_, err := r.clients[1].PutObject(ctx, r.bucket, k, strings.NewReader("first"), 5, minio.PutObjectOptions{})
		must("put", err)
	})
	const workers = 6
	owned := make([][]*history, workers)
	var all []*history
	for w := range workers {
		for i := range 40 {
			h := &history{key: fmt.Sprintf("own/%d/dir%d/k%d", w, i%8, i), possible: []string{""}, gone: true}
			owned[w] = append(owned[w], h)
			all = append(all, h)
		}
	}
	each(all, func(h *history) {
		if r := len(h.key) % 2; r == 0 || strings.HasSuffix(h.key, "0") {
			return
		}
		v := value(h.key, 0, 200)
		_, err := r.clients[0].PutObject(ctx, r.bucket, h.key, strings.NewReader(v), int64(len(v)), minio.PutObjectOptions{})
		must("put", err)
		h.possible, h.gone = []string{v}, false
	})
	listed, err := r.list(r.clients[1])
	must("list", err)
	for _, f := range still {
		f.info = listed[f.key]
		if f.info.Key == "" {
			log.Fatalf("setup: %q is not listed", f.key)
		}
	}

	// An upload that is opened before the move and finished during it.
	core := minio.Core{Client: r.clients[0]}
	id, err := core.NewMultipartUpload(ctx, r.bucket, "long/upload", minio.PutObjectOptions{})
	must("start upload", err)
	part1 := strings.Repeat("1", 5<<20)
	p1, err := core.PutObjectPart(ctx, r.bucket, "long/upload", id, 1, strings.NewReader(part1), int64(len(part1)), minio.PutObjectPartOptions{})
	must("part", err)

	var wg sync.WaitGroup
	for w := range workers {
		rng := rand.New(rand.NewPCG(r.rng.Uint64(), 1))
		wg.Add(2)
		go func() { defer wg.Done(); r.worker(rng, owned[w]) }()
		go func() { defer wg.Done(); r.reader(rand.New(rand.NewPCG(uint64(w), *seed)), all) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); r.contest(contested) }()
	sec(1.5)

	// Slow uploads that begin before the move and end during it.
	for gw, c := range r.clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("long/put-%d", gw)
			v := value(key, 1, 17<<20)
			err := r.timed("long put", func() error {
				_, err := c.PutObject(ctx, r.bucket, key, slow{bytes.NewReader([]byte(v)), 4 << 20}, int64(len(v)), minio.PutObjectOptions{DisableMultipart: true})
				return err
			})
			if err == nil {
				if got, _, err := r.get(r.clients[1-gw], key); err == nil && got != v {
					r.violation("%s: read %s", key, short(got))
				}
			}
		}()
	}
	sec(0.3)
	if s.before != nil {
		s.before()
	}
	moveStart := time.Now()
	moved := false
	for range 40 {
		for gw := range 2 {
			if _, err := r.admin(gw, "POST", "/move?to=pool&bucket="+r.bucket); err == nil {
				moved = true
				break
			}
		}
		if moved {
			break
		}
		sec(0.3)
	}
	faultDone := make(chan struct{})
	go func() {
		defer close(faultDone)
		sec(0.3 + 2*r.rng.Float64())
		if s.during != nil {
			s.during()
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		sec(8)
		err := r.timed("long upload", func() error {
			p2, err := core.PutObjectPart(ctx, r.bucket, "long/upload", id, 2, strings.NewReader("tail"), 4, minio.PutObjectPartOptions{})
			if err != nil {
				return err
			}
			_, err = core.CompleteMultipartUpload(ctx, r.bucket, "long/upload", id, []minio.CompletePart{{PartNumber: 1, ETag: p1.ETag}, {PartNumber: 2, ETag: p2.ETag}}, minio.PutObjectOptions{})
			return err
		})
		if err == nil {
			if got, _, err := r.get(r.clients[1], "long/upload"); err == nil && got != part1+"tail" {
				r.violation("long upload: read %s", short(got))
			}
		}
	}()
	finished := false
	for time.Since(moveStart) < 150*time.Second && !finished {
		sec(0.2)
		a, _ := r.admin(0, "GET", "/state?bucket="+r.bucket)
		b, _ := r.admin(1, "GET", "/state?bucket="+r.bucket)
		finished = a == "home pool" && b == "home pool"
	}
	moveTime := time.Since(moveStart)
	<-faultDone
	sec(1)
	close(r.stop)
	wg.Wait()
	if !finished {
		r.violation("the move did not finish within 150s")
		log.Printf("FAIL %s: %d operations, %d failed, violations %d", s.name, r.ops.Load(), r.errs.Load(), r.bad.Load())
		return false
	}

	// Everything must now be on the pool alone.
	pause("single")
	for gw, c := range r.clients {
		got, err := r.list(c)
		if err != nil {
			r.violation("final list: %v", err)
			continue
		}
		each(all, func(h *history) {
			v, _, err := r.get(c, h.key)
			if err != nil {
				r.violation("final read of %s: %v", h.key, err)
			} else if !slices.Contains(h.possible, v) {
				r.violation("final %s: %s, expected %v", h.key, short(v), shorts(h.possible))
			}
			if _, ok := got[h.key]; err == nil && ok != (v != "") {
				r.violation("final list and read of %s disagree", h.key)
			}
		})
		if gw == 1 {
			continue
		}
		each(still, func(f *fixed) {
			o := got[f.key]
			if o.ETag != f.info.ETag || o.Size != f.info.Size || !o.LastModified.Equal(f.info.LastModified) {
				r.violation("%s changed: %v %v %d, was %v %v %d", f.key, o.ETag, o.LastModified, o.Size, f.info.ETag, f.info.LastModified, f.info.Size)
			}
			v, info, err := r.get(c, f.key)
			if err != nil || v != f.v {
				r.violation("%s: read %s, %v", f.key, short(v), err)
			}
			if f.opt.CacheControl != "" {
				tags, err := c.StatObject(ctx, r.bucket, f.key, minio.StatObjectOptions{})
				if info.ContentType != f.opt.ContentType || info.Metadata.Get("Cache-Control") != f.opt.CacheControl || info.Metadata.Get("Content-Encoding") != f.opt.ContentEncoding || info.UserMetadata["Owner"] != "a b" || err != nil || tags.UserTagCount != 1 {
					r.violation("%s lost metadata: %v", f.key, info.Metadata)
				}
			}
		})
	}
	// Look behind the gateway: no tombstone may be left.
	raw, err := minio.New(fmt.Sprintf("127.0.0.1:2%d022", *cluster), &minio.Options{Creds: credentials.NewStaticV4("prototype", "prototype-secret", ""), Region: "us-east-1"})
	must("raw client", err)
	left := 0
	if direct, err := r.list(raw); err != nil {
		r.violation("direct list: %v", err)
	} else if got, err := r.list(r.clients[0]); err == nil {
		left = len(direct) - len(got)
	}
	if left != 0 {
		r.violation("%d tombstones are left", left)
	}
	unpause("single")
	if s.after != nil {
		// The missing server returns with outdated data. Nothing may change.
		s.after()
		sec(8)
		for gw, c := range r.clients {
			got, err := r.list(c)
			if err != nil {
				r.violation("list after the server returned: %v", err)
				continue
			}
			each(all, func(h *history) {
				v, _, err := r.get(c, h.key)
				_, listed := got[h.key]
				if err != nil || !slices.Contains(h.possible, v) || listed != (v != "") {
					r.violation("after the server returned, gateway %d: %s is %s, listed %v, expected %v, %v", gw+1, h.key, short(v), listed, shorts(h.possible), err)
				}
			})
		}
	}
	word := "ok  "
	if r.bad.Load() > 0 || s.name == "no fault" && r.errs.Load() > 0 {
		word = "FAIL"
	}
	log.Printf("%s %-48s move %4.1fs, %5d operations, %2d failed, %d broken downloads, slowest %4.1fs (%s), violations %d, total %.0fs",
		word, s.name, moveTime.Seconds(), r.ops.Load(), r.errs.Load(), r.broken.Load(), r.slowest.Seconds(), r.slowOp, r.bad.Load(), time.Since(begin).Seconds())
	for e, n := range r.errText {
		log.Printf("       %dx %s", n, e)
	}
	return word == "ok  "
}

func main() {
	flag.Parse()
	log.SetFlags(log.Ltime)
	for _, port := range []string{"001", "002", "020", "021", "022", "023"} {
		up := false
		for range 150 {
			path := "/health/ready"
			if port < "010" {
				path = "/"
			}
			resp, err := (&http.Client{Timeout: time.Second}).Get(fmt.Sprintf("http://127.0.0.1:2%d%s%s", *cluster, port, path))
			if err == nil {
				_ = resp.Body.Close()
				if up = resp.StatusCode == 200 || port < "010"; up {
					break
				}
			}
			sec(0.2)
		}
		if !up {
			log.Fatalf("port %s is not ready", port)
		}
	}
	ok, n := true, 0
	for round := range *rounds {
		for i, s := range scenarios {
			if *only != "" && !strings.Contains(s.name, *only) || i%*of != *cluster%*of {
				continue
			}
			n++
			r := &run{name: s.name, bucket: fmt.Sprintf("test-%d-%d", round, i), rng: rand.New(rand.NewPCG(*seed, uint64(round*100+i))), stop: make(chan struct{}), errText: map[string]int{}}
			ok = r.execute(s) && ok
			sec(2)
		}
	}
	if !ok || n == 0 {
		log.Print("FAILED")
		os.Exit(1)
	}
	log.Print("PASSED")
}
