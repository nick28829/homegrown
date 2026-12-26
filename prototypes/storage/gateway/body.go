package main

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// buffered is the largest body kept in memory. Such writes can be repeated on
// another server; larger ones are streamed and fail with their server.
const buffered = 16 << 20

// body returns the content of an upload and its size, without the framing
// that S3 clients add to sign it piece by piece.
func body(r *http.Request) (io.Reader, int64, error) {
	if !strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		if r.ContentLength < 0 {
			return nil, 0, errors.New("missing content length")
		}
		return r.Body, r.ContentLength, nil
	}
	size, err := strconv.ParseInt(r.Header.Get("X-Amz-Decoded-Content-Length"), 10, 64)
	return &chunked{r: bufio.NewReaderSize(r.Body, 64<<10)}, size, err
}

// chunked reads the aws-chunked encoding. It does not check the signatures.
type chunked struct {
	r    *bufio.Reader
	left int64
	err  error
}

func (c *chunked) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if c.left == 0 {
		line, err := c.r.ReadString('\n')
		if err != nil {
			c.err = io.ErrUnexpectedEOF
			return 0, c.err
		}
		size, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		if c.left, err = strconv.ParseInt(size, 16, 64); err != nil {
			c.err = err
			return 0, err
		}
		if c.left == 0 {
			_, _ = io.Copy(io.Discard, c.r) // trailers
			c.err = io.EOF
			return 0, io.EOF
		}
	}
	n, err := c.r.Read(p[:min(int64(len(p)), c.left)])
	c.left -= int64(n)
	if c.left == 0 && err == nil {
		_, err = c.r.Discard(2)
	}
	if err != nil {
		c.err = io.ErrUnexpectedEOF
	}
	return n, nil
}

// gated holds back the last byte of a body until gate returns. A server cannot
// complete a write before it has the last byte.
type gated struct {
	r    io.Reader
	left int64
	gate func() error
}

func (g *gated) Read(p []byte) (int, error) {
	if g.left <= 0 {
		return 0, io.EOF
	}
	if g.left == 1 {
		if err := g.gate(); err != nil {
			return 0, err
		}
	} else {
		p = p[:min(int64(len(p)), g.left-1)]
	}
	n, err := g.r.Read(p)
	g.left -= int64(n)
	if err == io.EOF && g.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}
