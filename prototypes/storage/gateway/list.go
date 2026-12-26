package main

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"homegrown.tech/prototypes/storage/s3"
)

type item struct {
	Key          string
	LastModified string
	ETag         string
	Size         int64
	StorageClass string
}

// lister reads a bucket in key order, a page at a time.
type lister struct {
	c              *s3.Client
	bucket, prefix string
	after          string
	page           []item
	last           bool // no pages after this one
}

// peek returns the next item, or nil at the end.
func (l *lister) peek(ctx context.Context) (*item, error) {
	for len(l.page) == 0 && !l.last {
		q := url.Values{"list-type": {"2"}, "encoding-type": {"url"}, "prefix": {l.prefix}, "max-keys": {"1000"}}
		if l.after != "" {
			q.Set("start-after", l.after)
		}
		status, _, body, err := l.c.Call(ctx, s3.Request{Method: "GET", Bucket: l.bucket, Query: q})
		if err != nil {
			return nil, err
		}
		if status != 200 {
			return nil, fmt.Errorf("%s: list %s: %d %.200s", l.c.Name, l.bucket, status, body)
		}
		var res struct {
			IsTruncated bool
			Contents    []item
		}
		if err := xml.Unmarshal(body, &res); err != nil {
			return nil, err
		}
		for i := range res.Contents {
			if res.Contents[i].Key, err = url.QueryUnescape(res.Contents[i].Key); err != nil {
				return nil, err
			}
		}
		l.page, l.last = res.Contents, !res.IsTruncated
		if len(l.page) == 0 && !l.last {
			return nil, fmt.Errorf("%s: empty page in the middle of %s", l.c.Name, l.bucket)
		}
	}
	if len(l.page) == 0 {
		return nil, nil
	}
	return &l.page[0], nil
}

func (l *lister) next() {
	l.after = l.page[0].Key
	l.page = l.page[1:]
}

// skip drops everything up to and including after.
func (l *lister) skip(after string) {
	for len(l.page) > 0 && l.page[0].Key <= after {
		l.page = l.page[1:]
	}
	l.after = max(l.after, after)
}

// merged returns the smallest key of all listers. The first one wins when
// several have it.
func merged(ctx context.Context, ls []*lister) (*item, error) {
	var best *item
	for _, l := range ls {
		it, err := l.peek(ctx)
		if err != nil {
			return nil, err
		}
		if it != nil && (best == nil || it.Key < best.Key) {
			best = it
		}
	}
	return best, nil
}

const afterAll = "\U0010FFFF" // sorts after every key with the same prefix

type listResult struct {
	XMLName               xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	Name                  string
	Prefix                string
	StartAfter            string `xml:",omitempty"`
	Delimiter             string `xml:",omitempty"`
	MaxKeys               int
	KeyCount              int
	IsTruncated           bool
	ContinuationToken     string `xml:",omitempty"`
	NextContinuationToken string `xml:",omitempty"`
	EncodingType          string `xml:",omitempty"`
	Contents              []item
	CommonPrefixes        []struct{ Prefix string }
}

// list answers ListObjectsV2 from both backends during a move. It groups keys
// itself, because a backend would also report prefixes that hold only
// tombstones.
func (g *gateway) list(w http.ResponseWriter, r *http.Request, b *bucket) {
	q := r.URL.Query()
	if q.Get("list-type") != "2" {
		fail(w, 501, "NotImplemented", "only ListObjectsV2 is supported")
		return
	}
	res := listResult{Name: b.name, Prefix: q.Get("prefix"), Delimiter: q.Get("delimiter"), StartAfter: q.Get("start-after"),
		ContinuationToken: q.Get("continuation-token"), EncodingType: q.Get("encoding-type"), MaxKeys: 1000}
	if n, err := strconv.Atoi(q.Get("max-keys")); err == nil && n >= 0 && n < 1000 {
		res.MaxKeys = n
	}
	after := res.StartAfter
	if t, err := base64.URLEncoding.DecodeString(res.ContinuationToken); err != nil {
		fail(w, 400, "InvalidArgument", "bad continuation token")
		return
	} else if len(t) > 0 {
		after = string(t)
	}
	st := b.state()
	ls := []*lister{{c: g.backends[st.target()], bucket: b.name, prefix: res.Prefix, after: after}}
	if st.readsBoth() {
		ls = append(ls, &lister{c: g.backends[st.At], bucket: b.name, prefix: res.Prefix, after: after})
	}
	enc := func(s string) string {
		if res.EncodingType == "url" {
			return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
		}
		return s
	}
	for {
		it, err := merged(r.Context(), ls)
		if err != nil {
			fail(w, 503, "SlowDown", err.Error())
			return
		}
		if it == nil {
			break
		}
		cur := *it
		if cur.ETag == tombstoneETag {
			for _, l := range ls {
				l.skip(cur.Key)
			}
			continue
		}
		if res.KeyCount == res.MaxKeys {
			res.IsTruncated = true
			res.NextContinuationToken = base64.URLEncoding.EncodeToString([]byte(after))
			break
		}
		res.KeyCount++
		after = cur.Key
		group := -1
		if res.Delimiter != "" {
			group = strings.Index(cur.Key[len(res.Prefix):], res.Delimiter)
		}
		if group >= 0 {
			p := cur.Key[:len(res.Prefix)+group+len(res.Delimiter)]
			res.CommonPrefixes = append(res.CommonPrefixes, struct{ Prefix string }{enc(p)})
			after = p + afterAll
		} else {
			cur.Key = enc(cur.Key)
			res.Contents = append(res.Contents, cur)
		}
		for _, l := range ls {
			l.skip(after)
		}
	}
	res.Prefix, res.Delimiter, res.StartAfter = enc(res.Prefix), enc(res.Delimiter), enc(res.StartAfter)
	w.Header().Set("Content-Type", "application/xml")
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(res)
}
