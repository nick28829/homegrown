package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"homegrown.tech/internal/agent"
	"homegrown.tech/internal/garden"
	"homegrown.tech/ui"
)

// ui shows the web interface on this computer, for gardens without a domain.
// It works as whoever signed in here.
func (c *cli) ui(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("ui", flag.ContinueOnError)
	port := f.Int("port", 0, "port on this computer, chosen by itself if you leave it out")
	if _, err := c.flags(f, args, 0, "ui [options]"); err != nil {
		return err
	}
	if err := c.call(ctx, "GET", "/api/v1/me", nil, nil); err != nil {
		return err
	}
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		return err
	}
	key := rand.Text()
	s := &http.Server{Handler: c.uiHandler(key), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); _ = s.Close() }()
	if err := c.print("Open this in a browser on this computer, and press Ctrl-C here when you are done:\n\n  http://%s/#local=%s\n\n", l.Addr(), key); err != nil {
		return err
	}
	if err := s.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// uiHandler passes requests on that know the key. Other programs, users and
// websites on this computer can reach the port as well.
func (c *cli) uiHandler(key string) http.Handler {
	m := http.NewServeMux()
	m.Handle("/", ui.Handler())
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		answer := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Homegrown-Web")), []byte(key)) != 1 {
			answer(http.StatusUnauthorized, garden.Error{Error: "open the address that homegrown ui printed"})
			return
		}
		in, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			answer(http.StatusBadRequest, garden.Error{Error: err.Error()})
			return
		}
		if len(in) == 0 {
			in = []byte("null")
		}
		if !json.Valid(in) {
			answer(http.StatusBadRequest, garden.Error{Error: "damaged request"})
			return
		}
		var out json.RawMessage
		if err := c.call(r.Context(), r.Method, r.URL.RequestURI(), json.RawMessage(in), &out); err != nil {
			code, e, ok := agent.Answer(err)
			if !ok {
				code, e = http.StatusBadGateway, garden.Error{Error: fmt.Sprintf("the garden does not answer: %v", err)}
			}
			answer(code, e)
			return
		}
		answer(http.StatusOK, out)
	})
	return m
}
