package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"homegrown.tech/prototypes/storage/s3"
)

// A tombstone marks a key as deleted on the new backend while the old one
// still has it. It is an object with this content. Its ETag identifies it in
// listings too. In production the content must be secret and per garden, so
// that no client can create one.
var (
	tombstone     = []byte("homegrown tombstone 5f0f5c0e-prototype")
	tombstoneETag = s3.MD5(tombstone)
)

func isTombstone(h http.Header) bool { return h.Get("Etag") == tombstoneETag }

// kept are the headers that belong to an object and are copied with it.
func kept(from http.Header) http.Header {
	h := http.Header{}
	for k, v := range from {
		switch k {
		case "Content-Type", "Content-Encoding", "Content-Language", "Content-Disposition", "Cache-Control", "Expires", "X-Amz-Website-Redirect-Location":
			h[k] = v
		default:
			if strings.HasPrefix(k, "X-Amz-Meta-") {
				h[k] = v
			}
		}
	}
	return h
}

var errChanged = errors.New("object changed while it was copied")

// copyObject copies key from the old to the new backend with its ETag,
// modification time, metadata and tags. Unless force is set it never replaces
// anything. It reports whether the old backend has the key.
func (g *gateway) copyObject(ctx context.Context, st State, bucket, key string, force bool) (found bool, err error) {
	for range 5 {
		if found, err = g.tryCopy(ctx, st, bucket, key, force); err == nil {
			return found, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return false, fmt.Errorf("copy %s/%s: %w", bucket, key, err)
}

func (g *gateway) tryCopy(ctx context.Context, st State, bucket, key string, force bool) (bool, error) {
	from, to := g.backends[st.At], g.backends[st.To]
	status, head, _, err := from.Call(ctx, s3.Request{Method: "HEAD", Bucket: bucket, Key: key})
	if err != nil {
		return false, err
	}
	if status == 404 {
		return false, nil
	}
	if status != 200 {
		return false, fmt.Errorf("HEAD: %d", status)
	}
	etag := head.Get("Etag")
	h := kept(head)
	if n := head.Get("X-Amz-Tagging-Count"); n != "" && n != "0" {
		if err := copyTags(ctx, from, bucket, key, h); err != nil {
			return false, err
		}
	}
	// Only the listing has the modification time in full precision.
	l := &lister{c: from, bucket: bucket, prefix: key}
	it, err := l.peek(ctx)
	if err != nil {
		return false, err
	}
	if it == nil || it.Key != key || it.ETag != etag {
		return false, errChanged
	}
	h.Set("X-Minio-Source-Mtime", it.LastModified)
	h.Set("X-Minio-Source-Replication-Request", "true")
	if !force && !g.unsafeOverwrite {
		h.Set("If-None-Match", "*")
	}

	if _, parts, multi := strings.Cut(strings.Trim(etag, `"`), "-"); multi {
		n, err := strconv.Atoi(parts)
		if err != nil {
			return false, fmt.Errorf("unknown ETag %s", etag)
		}
		return true, copyParts(ctx, from, to, bucket, key, etag, n, h)
	}
	resp, err := from.Do(ctx, s3.Request{Method: "GET", Bucket: bucket, Key: key, Header: http.Header{"If-Match": {etag}}})
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return false, errChanged
	}
	// The new backend rejects the copy if it does not match the old ETag.
	sum, err := hex.DecodeString(strings.Trim(etag, `"`))
	if err != nil || len(sum) != md5.Size {
		return false, fmt.Errorf("unknown ETag %s", etag)
	}
	h.Set("Content-Md5", base64.StdEncoding.EncodeToString(sum))
	put := s3.Request{Method: "PUT", Bucket: bucket, Key: key, Header: h, Timeout: time.Minute}
	if resp.ContentLength <= buffered {
		if put.Body, err = io.ReadAll(resp.Body); err != nil {
			return false, err
		}
	} else {
		put.Stream, put.Size = resp.Body, resp.ContentLength
	}
	if g.unsafeOverwrite {
		time.Sleep(300 * time.Millisecond) // make the overlap likely
	}
	status, _, body, err := to.Call(ctx, put)
	if err != nil {
		return false, err
	}
	if status != 200 && status != 412 {
		return false, fmt.Errorf("PUT: %d %.200s", status, body)
	}
	return true, nil
}

func copyTags(ctx context.Context, from *s3.Client, bucket, key string, h http.Header) error {
	status, _, body, err := from.Call(ctx, s3.Request{Method: "GET", Bucket: bucket, Key: key, Query: url.Values{"tagging": {""}}})
	if err != nil || status != 200 {
		return fmt.Errorf("tags: %d %w", status, err)
	}
	var t struct {
		TagSet struct{ Tag []struct{ Key, Value string } }
	}
	if err := xml.Unmarshal(body, &t); err != nil {
		return err
	}
	v := url.Values{}
	for _, tag := range t.TagSet.Tag {
		v.Set(tag.Key, tag.Value)
	}
	h.Set("X-Amz-Tagging", v.Encode())
	return nil
}

type completedPart struct {
	PartNumber int
	ETag       string
}

// copyParts repeats the original part sizes, because the ETag depends on them.
func copyParts(ctx context.Context, from, to *s3.Client, bucket, key, etag string, n int, h http.Header) error {
	start := h.Clone()
	start.Del("If-None-Match")
	status, _, body, err := to.Call(ctx, s3.Request{Method: "POST", Bucket: bucket, Key: key, Query: url.Values{"uploads": {""}}, Header: start})
	if err != nil {
		return err
	}
	var up struct{ UploadId string }
	if err := xml.Unmarshal(body, &up); err != nil || status != 200 || up.UploadId == "" {
		return fmt.Errorf("start upload: %d %.200s", status, body)
	}
	done := false
	defer func() {
		if !done {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, _, _ = to.Call(ctx, s3.Request{Method: "DELETE", Bucket: bucket, Key: key, Query: url.Values{"uploadId": {up.UploadId}}, NoRetry: true})
		}
	}()
	all := md5.New()
	var list struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Part    []completedPart
	}
	for i := 1; i <= n; i++ {
		resp, err := from.Do(ctx, s3.Request{Method: "GET", Bucket: bucket, Key: key, Query: url.Values{"partNumber": {strconv.Itoa(i)}}, Header: http.Header{"If-Match": {etag}}})
		if err != nil {
			return err
		}
		if resp.StatusCode/100 != 2 {
			_ = resp.Body.Close()
			return errChanged
		}
		put := s3.Request{Method: "PUT", Bucket: bucket, Key: key, Query: url.Values{"partNumber": {strconv.Itoa(i)}, "uploadId": {up.UploadId}}, Timeout: time.Minute}
		if resp.ContentLength <= buffered {
			put.Body, err = io.ReadAll(resp.Body)
		} else {
			put.Stream, put.Size = resp.Body, resp.ContentLength
		}
		if err != nil {
			_ = resp.Body.Close()
			return err
		}
		status, ph, body, err := to.Call(ctx, put)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		if status != 200 {
			return fmt.Errorf("part %d: %d %.200s", i, status, body)
		}
		sum, _ := hex.DecodeString(strings.Trim(ph.Get("Etag"), `"`))
		all.Write(sum)
		list.Part = append(list.Part, completedPart{i, ph.Get("Etag")})
	}
	// Compare before the object becomes visible.
	if got := fmt.Sprintf(`"%x-%d"`, all.Sum(nil), n); got != etag {
		return fmt.Errorf("copy has ETag %s, want %s", got, etag)
	}
	var doc bytes.Buffer
	if err := xml.NewEncoder(&doc).Encode(list); err != nil {
		return err
	}
	status, _, body, err = to.Call(ctx, s3.Request{Method: "POST", Bucket: bucket, Key: key, Query: url.Values{"uploadId": {up.UploadId}}, Header: h, Body: doc.Bytes(), Timeout: time.Minute, NoRetry: true})
	if err != nil {
		return err
	}
	if status == 412 || bytes.Contains(body, []byte("PreconditionFailed")) {
		return nil
	}
	if status != 200 || bytes.Contains(body, []byte("<Error>")) {
		return fmt.Errorf("complete: %d %.200s", status, body)
	}
	done = true
	return nil
}

// shadow makes sure the new backend has an answer for key: a copy, something
// newer, or a tombstone. After that the old backend's version is never read.
func (g *gateway) shadow(ctx context.Context, st State, bucket, key string) error {
	if st.Phase != Move {
		return nil // everything has been copied already
	}
	to := g.backends[st.To]
	status, _, _, err := to.Call(ctx, s3.Request{Method: "HEAD", Bucket: bucket, Key: key})
	if err != nil {
		return err
	}
	if status == 200 {
		return nil
	}
	if status != 404 {
		return fmt.Errorf("HEAD: %d", status)
	}
	found, err := g.copyObject(ctx, st, bucket, key, false)
	if err != nil || found {
		return err
	}
	status, _, _, err = to.Call(ctx, s3.Request{Method: "PUT", Bucket: bucket, Key: key, Body: tombstone, Header: http.Header{"If-None-Match": {"*"}}})
	if err == nil && status != 200 && status != 412 {
		err = fmt.Errorf("tombstone: %d", status)
	}
	return err
}
