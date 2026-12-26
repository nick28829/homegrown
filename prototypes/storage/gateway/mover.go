package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"

	"homegrown.tech/prototypes/storage/s3"

	"go.etcd.io/etcd/client/v3/concurrency"
)

// runMover moves buckets while this gateway holds the mover lock. The lock
// only avoids duplicate work. Two movers at once would do no harm, because
// each step is conditional.
func (g *gateway) runMover(ctx context.Context) {
	for ctx.Err() == nil {
		s, err := concurrency.NewSession(g.store.etcd, concurrency.WithTTL(5), concurrency.WithContext(ctx))
		if err == nil {
			m := concurrency.NewMutex(s, "/mover")
			if err = m.Lock(ctx); err == nil {
				log.Print("MOVER active")
				held, cancel := context.WithCancel(ctx)
				go func() { <-s.Done(); cancel() }()
				for held.Err() == nil {
					for _, name := range g.store.names() {
						if b := g.store.bucket(name); b.state().Phase != Home {
							var err error
							for err == nil && held.Err() == nil && b.state().Phase != Home {
								err = g.step(held, b)
							}
							if err != nil && held.Err() == nil {
								log.Printf("MOVER %s: %v", name, err)
							}
						}
					}
					time.Sleep(100 * time.Millisecond)
				}
				cancel()
			}
			_ = s.Close()
		}
		time.Sleep(time.Second)
	}
}

// step takes a bucket through one phase.
func (g *gateway) step(ctx context.Context, b *bucket) error {
	b.mu.Lock()
	st, rev := b.st, b.rev
	b.mu.Unlock()
	next := func(phase string) error {
		n := st
		n.Phase = phase
		if phase == Sweep {
			n = State{Phase: Sweep, At: st.To}
		}
		_, err := g.store.set(ctx, b.name, n, rev)
		if err == nil {
			g.waitRev(b, rev)
		}
		return err
	}
	confirmed := func(d time.Duration) error {
		c, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		go func() { // stop early if the phase has changed
			for c.Err() == nil {
				if b.revision() != rev {
					cancel()
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
		if err := g.store.confirmed(c, b.name, rev, g.members); err != nil {
			return fmt.Errorf("%s: not every gateway has confirmed", st.Phase)
		}
		return nil
	}
	switch st.Phase {
	case Announce:
		status, _, body, err := g.backends[st.To].Call(ctx, s3.Request{Method: "PUT", Bucket: b.name})
		if err != nil {
			return err
		}
		if status != 200 && status != 409 {
			return fmt.Errorf("create bucket: %d %.200s", status, body)
		}
		// Anything left from earlier would hide newer objects.
		l := &lister{c: g.backends[st.To], bucket: b.name}
		if it, err := l.peek(ctx); err != nil || it != nil {
			return fmt.Errorf("the bucket on %s must be empty (%v)", st.To, err)
		}
		if g.unsafeNoFreeze {
			return next(Move)
		}
		if err := confirmed(30 * time.Second); err != nil {
			return err
		}
		return next(Freeze)
	case Freeze:
		start := time.Now()
		if confirmed(4*time.Second) != nil {
			log.Printf("MOVER %s: freeze took too long, trying again later", b.name)
			err := next(Announce)
			time.Sleep(time.Second)
			return err
		}
		err := next(Move)
		log.Printf("MOVER %s: froze writes for %dms", b.name, time.Since(start).Milliseconds())
		return err
	case Move:
		if err := confirmed(30 * time.Second); err != nil && !g.unsafeNoFreeze {
			return err
		}
		for {
			missing, err := g.copyMissing(ctx, st, b.name)
			if err != nil {
				return err
			}
			if missing == 0 {
				break
			}
		}
		if n, err := g.openUploads(ctx, st, b.name); err != nil || n > 0 {
			if err == nil {
				time.Sleep(500 * time.Millisecond)
			}
			return err
		}
		return next(Settle)
	case Settle:
		if err := confirmed(30 * time.Second); err != nil {
			return err
		}
		return next(Sweep)
	case Sweep:
		if err := confirmed(30 * time.Second); err != nil {
			return err
		}
		if left, err := g.sweep(ctx, st, b.name); err != nil || left > 0 {
			return fmt.Errorf("sweep: %d tombstones left, %w", left, err)
		}
		return next(Home)
	}
	return nil
}

// waitRev waits until this gateway has seen a state newer than rev.
func (g *gateway) waitRev(b *bucket, rev int64) {
	for range 200 {
		if b.revision() > rev {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// copyMissing copies every object the new backend has no answer for.
func (g *gateway) copyMissing(ctx context.Context, st State, bucket string) (missing int, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	from := &lister{c: g.backends[st.At], bucket: bucket}
	to := &lister{c: g.backends[st.To], bucket: bucket}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for ctx.Err() == nil {
		it, err := from.peek(ctx)
		if err != nil {
			cancel(err)
			break
		}
		if it == nil {
			break
		}
		key := it.Key
		from.next()
		have, err := to.peek(ctx)
		for err == nil && have != nil && have.Key < key {
			to.next()
			have, err = to.peek(ctx)
		}
		if err != nil {
			cancel(err)
			break
		}
		if have != nil && have.Key == key {
			continue
		}
		missing++
		if g.copyRate > 0 {
			time.Sleep(time.Second / time.Duration(g.copyRate))
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if _, err := g.copyObject(ctx, st, bucket, key, false); err != nil {
				cancel(err)
			}
		}()
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return missing, err
	}
	log.Printf("MOVER %s: pass copied %d objects", bucket, missing)
	return missing, nil
}

func (g *gateway) openUploads(ctx context.Context, st State, bucket string) (int, error) {
	status, _, body, err := g.backends[st.At].Call(ctx, s3.Request{Method: "GET", Bucket: bucket, Query: url.Values{"uploads": {""}}})
	if err != nil {
		return 0, err
	}
	var res struct{ Upload []struct{ Key string } }
	if err := xml.Unmarshal(body, &res); err != nil || status != 200 {
		return 0, fmt.Errorf("list uploads: %d %.200s", status, body)
	}
	return len(res.Upload), nil
}

// sweep removes tombstones after a move. The condition protects a key that a
// client writes again at the same time.
func (g *gateway) sweep(ctx context.Context, st State, bucket string) (left int, err error) {
	c := g.backends[st.At]
	l := &lister{c: c, bucket: bucket}
	for {
		it, err := l.peek(ctx)
		if err != nil || it == nil {
			return left, err
		}
		if it.ETag == tombstoneETag {
			status, _, _, err := c.Call(ctx, s3.Request{Method: "DELETE", Bucket: bucket, Key: it.Key, Header: http.Header{"If-Match": {tombstoneETag}}})
			if err != nil || status/100 != 2 && status != 412 && status != 404 {
				left++
			}
		}
		l.next()
	}
}
