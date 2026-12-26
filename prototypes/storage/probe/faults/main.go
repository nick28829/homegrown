// Shows two RustFS problems without any gateway involved:
// downloads of multipart objects that break when the object is replaced, and
// repeated deletes that fail while a pool server is down.
package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"homegrown.tech/prototypes/storage/s3"
)

var ctx = context.Background()

func multipart(c *s3.Client, b, k string, fill byte) {
	_, _, body, _ := c.Call(ctx, s3.Request{Method: "POST", Bucket: b, Key: k, Query: url.Values{"uploads": {""}}})
	var up struct{ UploadId string }
	_ = xml.Unmarshal(body, &up)
	doc := "<CompleteMultipartUpload>"
	for i, n := range []int{5 << 20, 5 << 20, 1 << 20} {
		_, h, _, _ := c.Call(ctx, s3.Request{Method: "PUT", Bucket: b, Key: k, Query: url.Values{"partNumber": {fmt.Sprint(i + 1)}, "uploadId": {up.UploadId}}, Body: bytes.Repeat([]byte{fill}, n)})
		doc += fmt.Sprintf("<Part><PartNumber>%d</PartNumber><ETag>%s</ETag></Part>", i+1, h.Get("Etag"))
	}
	_, _, _, _ = c.Call(ctx, s3.Request{Method: "POST", Bucket: b, Key: k, Query: url.Values{"uploadId": {up.UploadId}}, Body: []byte(doc + "</CompleteMultipartUpload>"), Timeout: time.Minute})
}

func main() {
	hosts := flag.String("hosts", "", "")
	d := flag.Duration("for", 15*time.Second, "")
	flag.Parse()
	c := s3.New("rustfs", strings.Split(*hosts, ","), "prototype", "prototype-secret")
	c.Watch(ctx)
	time.Sleep(1500 * time.Millisecond)
	b := fmt.Sprintf("faults-%d", time.Now().Unix())
	_, _, _, _ = c.Call(ctx, s3.Request{Method: "PUT", Bucket: b})
	end := time.Now().Add(*d)
	var wg sync.WaitGroup
	spawn := func(n int, f func(i int)) {
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for time.Now().Before(end) {
					f(i)
				}
			}()
		}
	}

	var whole, broken atomic.Int64
	spawn(3, func(i int) { multipart(c, b, fmt.Sprint("big", i), byte('a'+rand.IntN(26))) })
	spawn(6, func(i int) {
		resp, err := c.Do(ctx, s3.Request{Method: "GET", Bucket: b, Key: fmt.Sprint("big", i%3)})
		if err != nil || resp.StatusCode != 200 {
			time.Sleep(20 * time.Millisecond)
			return
		}
		n, err := io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if err == nil {
			whole.Add(1)
		} else if broken.Add(1) == 1 {
			fmt.Printf("download broke after %d of %d bytes: %v\n", n, resp.ContentLength, err)
		}
	})
	wg.Wait()
	fmt.Printf("downloads while the object is replaced: %d whole, %d broken\n", whole.Load(), broken.Load())

	del := func(what, k string) {
		status, _, body, err := c.Call(ctx, s3.Request{Method: "DELETE", Bucket: b, Key: k, NoRetry: true})
		get, _, _, _ := c.Call(ctx, s3.Request{Method: "GET", Bucket: b, Key: k, NoRetry: true})
		fmt.Printf("delete %-28s %d %v (then GET: %d) %.110s\n", what+":", status, err, get, strings.ReplaceAll(string(body), "\n", ""))
	}
	put := func(k string) {
		_, _, _, _ = c.Call(ctx, s3.Request{Method: "PUT", Bucket: b, Key: k, Body: []byte("x")})
	}
	del("a key that never existed", "never")
	put("once")
	del("an existing key", "once")
	del("the same key again", "once")
	time.Sleep(5 * time.Second)
	del("and again after 5s", "once")
	put("once")
	del("after writing it again", "once")
}
