//go:build linux

// The fault tests run the real homegrown binary on simulated servers and
// check that the garden survives what it promises to survive.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	only := flag.String("only", "", "run scenarios whose name contains this")
	parallel := flag.Int("parallel", 4, "scenarios at the same time")
	rounds := flag.Int("rounds", 1, "how often to run each scenario")
	flag.Parse()

	var wg sync.WaitGroup
	var mu sync.Mutex
	slots := make(chan struct{}, *parallel)
	failed, ran := 0, 0
	for round := range *rounds {
		for i, s := range scenarios {
			if !strings.Contains(s.name, *only) {
				continue
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				w := &world{id: fmt.Sprintf("%d.%d", round+1, i+1), start: time.Now()}
				w.run(s)
				mu.Lock()
				defer mu.Unlock()
				ran++
				state := "ok  "
				if len(w.failed) > 0 {
					failed++
					state = "FAIL"
				}
				fmt.Printf("%s %-4s %-24s %4.0fs  %s\n", state, w.id, s.name, time.Since(w.start).Seconds(), strings.Join(w.facts, "; "))
				for _, f := range w.failed {
					fmt.Printf("     %s\n", f)
				}
			})
		}
	}
	wg.Wait()
	fmt.Printf("%d of %d scenarios passed\n", ran-failed, ran)
	if failed > 0 || ran == 0 {
		os.Exit(1)
	}
}

func (w *world) run(s scenario) {
	w.dir = filepath.Join("/results", w.id)
	must(os.RemoveAll(w.dir))
	must(os.MkdirAll(w.dir, 0o755))
	var err error
	w.log, err = os.Create(filepath.Join(w.dir, "scenario.log"))
	must(err)
	defer func() {
		if r := recover(); r != nil {
			s, ok := r.(stop)
			if !ok {
				panic(r)
			}
			w.fail("stopped: %v", s.error)
			for _, n := range w.nodes {
				if n.agent != nil {
					out, err := n.cli("status")
					w.logf("%s: %v\n%s", n.name, err, out)
					out, err = n.cli("apps")
					w.logf("%s: %v\n%s", n.name, err, out)
				}
			}
		}
		for _, n := range w.nodes {
			n.stopAgent(syscall.SIGKILL)
		}
		for _, c := range w.tools {
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	}()
	w.addNS("inet")
	s.run(w)
}
