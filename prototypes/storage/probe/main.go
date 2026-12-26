// Checks the RustFS behaviour that the bucket move depends on.
package main

import (
	"context"
	"encoding/xml"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"homegrown.tech/prototypes/storage/s3"
)

var (
	ctx    = context.Background()
	failed bool
)

func check(name string, ok bool, detail string, args ...any) {
	word := "ok  "
	if !ok {
		word, failed = "FAIL", true
	}
	fmt.Printf("%s %-58s %s\n", word, name, fmt.Sprintf(detail, args...))
}

func h(kv ...string) http.Header {
	r := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		r.Set(kv[i], kv[i+1])
	}
	return r
}

type result struct {
	status int
	etag   string
	err    error
}

// call sends the call to one fixed server, so that races cross servers.
func call(c *s3.Client, n int, r s3.Request) (result, []byte) {
	one := s3.Client{Name: c.Name, Hosts: c.Hosts[n%len(c.Hosts) : n%len(c.Hosts)+1], Access: c.Access, Secret: c.Secret, HTTP: c.HTTP}
	resp, err := one.Once(ctx, one.Hosts[0], r)
	if err != nil {
		return result{err: err}, nil
	}
	defer func() { _ = resp.Body.Close() }()
	b := new(strings.Builder)
	buf := make([]byte, 32<<10)
	for {
		k, err := resp.Body.Read(buf)
		b.Write(buf[:k])
		if err != nil {
			break
		}
	}
	return result{resp.StatusCode, resp.Header.Get("Etag"), nil}, []byte(b.String())
}

func main() {
	hosts := flag.String("hosts", "localhost:19001,localhost:19002,localhost:19003", "")
	n := flag.Int("n", 150, "keys per race")
	flag.Parse()
	c := s3.New("probe", strings.Split(*hosts, ","), "probeadmin", "probesecret")
	alive := []int{}
	for i := range c.Hosts {
		if r, _ := call(c, i, s3.Request{Method: "GET"}); r.err == nil && r.status == 200 {
			alive = append(alive, i)
		}
	}
	fmt.Println("servers answering:", len(alive))
	node := func(i int) int { return alive[i%len(alive)] }
	b := fmt.Sprintf("probe-%d", time.Now().UnixNano())
	r, _ := call(c, node(0), s3.Request{Method: "PUT", Bucket: b})
	check("create bucket", r.status == 200, "%v", r)
	put := func(i int, k, v string, hd http.Header) result {
		r, _ := call(c, node(i), s3.Request{Method: "PUT", Bucket: b, Key: k, Body: []byte(v), Header: hd})
		return r
	}
	get := func(i int, k string) (result, string) {
		r, body := call(c, node(i), s3.Request{Method: "GET", Bucket: b, Key: k})
		return r, string(body)
	}
	del := func(i int, k string, hd http.Header) result {
		r, _ := call(c, node(i), s3.Request{Method: "DELETE", Bucket: b, Key: k, Header: hd})
		return r
	}
	star := h("If-None-Match", "*")

	r = put(0, "a b/ü+&=.txt", "1", nil)
	r2 := put(1, "a b/ü+&=.txt", "2", star)
	check("PUT If-None-Match:* on existing key", r.status == 200 && r2.status == 412, "%d then %d", r.status, r2.status)
	r3 := put(2, "a b/ü+&=.txt", "3", h("If-Match", s3.MD5([]byte("x"))))
	r4 := put(2, "a b/ü+&=.txt", "3", h("If-Match", s3.MD5([]byte("1"))))
	check("PUT If-Match wrong / right", r3.status == 412 && r4.status == 200, "%d, %d", r3.status, r4.status)
	r5 := del(0, "a b/ü+&=.txt", h("If-Match", s3.MD5([]byte("x"))))
	r6, _ := get(1, "a b/ü+&=.txt")
	r7 := del(0, "a b/ü+&=.txt", h("If-Match", s3.MD5([]byte("3"))))
	r8, _ := get(1, "a b/ü+&=.txt")
	check("DELETE If-Match wrong / right", r5.status == 412 && r6.status == 200 && r7.status == 204 && r8.status == 404, "%d (GET %d), %d (GET %d)", r5.status, r6.status, r7.status, r8.status)

	// Races. Every key gets the same contest between several servers.
	race := func(name string, f func(i int) string) {
		start := time.Now()
		var mu sync.Mutex
		bad := map[string]int{}
		var wg sync.WaitGroup
		sem := make(chan struct{}, 12)
		for i := range *n {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				if e := f(i); e != "" {
					mu.Lock()
					bad[e]++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		check(name, len(bad) == 0, "%d keys, %.1fs %v", *n, time.Since(start).Seconds(), bad)
	}
	together := func(fs ...func()) {
		var wg sync.WaitGroup
		for _, f := range fs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(time.Duration(rand.IntN(3000)) * time.Microsecond)
				f()
			}()
		}
		wg.Wait()
	}

	race("race: 6 creators, exactly one wins", func(i int) string {
		k := fmt.Sprintf("create/%d", i)
		var res [6]result
		fs := []func(){}
		for w := range 6 {
			fs = append(fs, func() { res[w] = put(w, k, fmt.Sprint("w", w), star) })
		}
		together(fs...)
		wins, w := 0, -1
		for j, r := range res {
			if r.status == 200 {
				wins, w = wins+1, j
			} else if r.status != 412 && r.status != 409 && r.status != 503 {
				return fmt.Sprintf("status %d %v", r.status, r.err)
			}
		}
		_, v := get(i, k)
		if wins != 1 {
			return fmt.Sprintf("%d winners", wins)
		}
		if v != fmt.Sprint("w", w) {
			return "content is not the winner's"
		}
		return ""
	})
	race("race: copier's create never replaces a client's write", func(i int) string {
		k := fmt.Sprintf("over/%d", i)
		var a, z result
		together(func() { a = put(i, k, "old", star) }, func() { z = put(i+1, k, "new", nil) })
		if z.status != 200 {
			return fmt.Sprintf("client write: %d %v", z.status, z.err)
		}
		if _, v := get(i+2, k); v != "new" {
			return fmt.Sprintf("client write lost, copier got %d", a.status)
		}
		return ""
	})
	race("race: conditional delete never removes a newer write", func(i int) string {
		k := fmt.Sprintf("clean/%d", i)
		put(i, k, "tombstone", nil)
		var d, z result
		together(func() { d = del(i, k, h("If-Match", s3.MD5([]byte("tombstone")))) }, func() { z = put(i+1, k, "new", nil) })
		if z.status != 200 {
			return fmt.Sprintf("client write: %d", z.status)
		}
		if _, v := get(i+2, k); v != "new" {
			return fmt.Sprintf("client write lost, delete got %d", d.status)
		}
		return ""
	})
	part := strings.Repeat("x", 5<<20)
	mpu := func(i int, k string, hd http.Header) (result, string) {
		_, body := call(c, node(i), s3.Request{Method: "POST", Bucket: b, Key: k, Query: url.Values{"uploads": {""}}})
		var in struct{ UploadId string }
		_ = xml.Unmarshal(body, &in)
		p := "<CompleteMultipartUpload>"
		for n, data := range []string{part, "tail"} {
			r, _ := call(c, node(i), s3.Request{Method: "PUT", Bucket: b, Key: k, Body: []byte(data), Query: url.Values{"partNumber": {fmt.Sprint(n + 1)}, "uploadId": {in.UploadId}}})
			p += fmt.Sprintf("<Part><PartNumber>%d</PartNumber><ETag>%s</ETag></Part>", n+1, r.etag)
		}
		r, body := call(c, node(i), s3.Request{Method: "POST", Bucket: b, Key: k, Header: hd, Body: []byte(p + "</CompleteMultipartUpload>"), Query: url.Values{"uploadId": {in.UploadId}}})
		return r, string(body)
	}
	m, body := mpu(0, "big", star)
	m2, body2 := mpu(1, "big", star)
	check("multipart If-None-Match:* new / existing", m.status == 200 && !strings.Contains(body, "<Error>") && (m2.status == 412 || strings.Contains(body2, "PreconditionFailed")), "%d, %d", m.status, m2.status)
	resp, err := c.Once(ctx, c.Hosts[node(1)], s3.Request{Method: "GET", Bucket: b, Key: "big", Query: url.Values{"partNumber": {"1"}}})
	if err == nil {
		_ = resp.Body.Close()
		check("GET partNumber returns one part", resp.ContentLength == 5<<20 && resp.Header.Get("X-Amz-Mp-Parts-Count") == "2", "%d bytes, %s parts", resp.ContentLength, resp.Header.Get("X-Amz-Mp-Parts-Count"))
	}
	past := h("X-Minio-Source-Mtime", "2020-01-02T03:04:05.678Z", "X-Minio-Source-Replication-Request", "true", "If-None-Match", "*")
	r = put(0, "past", "x", past)
	_, page := call(c, node(1), s3.Request{Method: "GET", Bucket: b, Query: url.Values{"list-type": {"2"}, "prefix": {"past"}}})
	check("a copy can keep the original modification time", r.status == 200 && strings.Contains(string(page), "<LastModified>2020-01-02T03:04:05.678Z<"), "%d", r.status)
	old := *n
	*n = min(*n, 40)
	race("race: multipart create never replaces a client's write", func(i int) string {
		k := fmt.Sprintf("mover/%d", i)
		var z result
		together(func() { mpu(i, k, star) }, func() { time.Sleep(time.Duration(rand.IntN(60)) * time.Millisecond); z = put(i+1, k, "new", nil) })
		if z.status != 200 {
			return fmt.Sprintf("client write: %d", z.status)
		}
		if _, v := get(i+2, k); v != "new" {
			return "client write lost"
		}
		return ""
	})
	*n = old
	if failed {
		os.Exit(1)
	}
}
