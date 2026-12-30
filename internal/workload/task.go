package workload

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"time"

	"homegrown.tech/internal/garden"
	"homegrown.tech/internal/system"
)

const (
	fileStarted = "started.json" // when the task began
	fileResult  = "result.json"  // how it ended

	tooMuch = "it wrote more than 10 GB outside of its volumes"
)

// runOnce runs a task. It must not run twice, even if the agent or the server
// restarts, so each step is recorded on the disk first.
func (w *worker) runOnce(ctx context.Context) {
	var e Exit
	result := filepath.Join(w.c.Dir, fileResult)
	if err := system.ReadJSON(result, &e); err == nil {
		w.done(ctx, e)
		return
	}
	attempts := 0
	for ctx.Err() == nil {
		var err error
		if e, err = w.attempt(ctx); err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		w.message(err.Error())
		log.Printf("task %s of %s: %v", w.c.ID, w.c.AppKey(), err)
		if attempts++; attempts == 5 {
			e = Exit{-1, err.Error()}
			break
		}
		pause(ctx, w.m.delays.seconds(5*attempts))
	}
	if ctx.Err() != nil {
		return
	}
	for ctx.Err() == nil {
		err := system.WriteJSON(result, e)
		if err == nil || errors.Is(err, fs.ErrNotExist) { // it never got a directory
			break
		}
		log.Printf("task %s: %v", w.c.ID, err)
		pause(ctx, w.m.delays.seconds(5))
	}
	w.done(ctx, e)
}

func (w *worker) done(ctx context.Context, e Exit) {
	for ctx.Err() == nil {
		err := w.m.run.Remove(ctx, w.c.ID, 0) // only its output stays
		if err == nil {
			break
		}
		log.Printf("task %s: %v", w.c.ID, err)
		pause(ctx, w.m.delays.seconds(5))
	}
	w.set(func(s *garden.ReplicaState) {
		s.Done, s.Code, s.Message = true, e.Code, ""
		if e.Code != 0 {
			s.Message = e.Text
		}
	})
	<-ctx.Done()
}

// attempt returns an error only if the task has not begun.
func (w *worker) attempt(ctx context.Context) (Exit, error) {
	run, d := w.m.run, w.m.delays
	var began time.Time
	started := filepath.Join(w.c.Dir, fileStarted)
	err := system.ReadJSON(started, &began)
	if errors.Is(err, fs.ErrNotExist) {
		err = w.launch(ctx, func() error {
			began = time.Now()
			return system.WriteJSON(started, began)
		})
		if err != nil && !began.IsZero() {
			return Exit{-1, err.Error()}, nil
		}
	}
	if err != nil {
		return Exit{}, err
	}
	w.message("running")
	type result struct {
		e   Exit
		err error
	}
	ended := make(chan result, 1)
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	watch := func() { e, err := run.Wait(wait, w.c.ID); ended <- result{e, err} }
	go watch()
	stop := func(why string) (Exit, error) {
		for ctx.Err() == nil {
			err := run.Remove(ctx, w.c.ID, stopGrace)
			if err == nil {
				break
			}
			log.Printf("task %s: %v", w.c.ID, err)
			pause(ctx, d.seconds(5))
		}
		return Exit{-1, why}, nil
	}
	limit := time.Duration(w.c.Spec.Timeout) * 60 * d.Unit
	for ctx.Err() == nil {
		select {
		case r := <-ended:
			if r.err != nil { // the runtime restarts, for example
				pause(ctx, d.seconds(2))
				go watch()
				continue
			}
			if line := lastLine(w.c.Log); r.e.Code != 0 && line != "" {
				r.e.Text += ". Its last output was: " + line
			}
			return r.e, nil
		case <-time.After(d.seconds(5)):
		case <-ctx.Done():
		}
		if err := rotate(w.c.Log); err != nil {
			log.Printf("task %s: %v", w.c.ID, err)
		}
		if time.Since(began) > limit {
			return stop(fmt.Sprintf("it was stopped because it took longer than %d minutes", w.c.Spec.Timeout))
		}
		if n, err := run.Disk(ctx, w.c.ID); err == nil && n > maxDisk {
			return stop(tooMuch)
		}
	}
	return Exit{}, ctx.Err()
}
