// The simulator builds small internets with routers, servers and faults, and
// checks that the agents keep the servers connected.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func main() {
	only := flag.String("only", "", "run scenarios whose name contains one of these, separated by commas")
	parallel := flag.Int("parallel", 6, "scenarios at the same time")
	rounds := flag.Int("rounds", 1, "how often to run each scenario")
	unsafe := flag.String("unsafe", "", "switch off a mechanism of the agent")
	flag.Parse()

	var wg sync.WaitGroup
	slots := make(chan struct{}, *parallel)
	var mu sync.Mutex
	failed, ran := 0, 0
	for round := range *rounds {
		for i, s := range scenarios {
			if !selected(s, *only) {
				continue
			}
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				w := &world{id: fmt.Sprintf("%d.%d", round+1, i+1), unsafe: *unsafe, start: time.Now(), fast: s.manual}
				w.run(s, *unsafe)
				mu.Lock()
				defer mu.Unlock()
				ran++
				state := "ok  "
				if len(w.failed) > 0 {
					failed++
					state = "FAIL"
				}
				fmt.Printf("%s %-4s %-28s %4.0fs  %s\n", state, w.id, s.name, time.Since(w.start).Seconds(), strings.Join(w.facts, "; "))
				for _, f := range w.failed {
					fmt.Printf("     %s\n", f)
				}
			}()
		}
	}
	wg.Wait()
	fmt.Printf("%d of %d scenarios passed\n", ran-failed, ran)
	if failed > 0 || ran == 0 {
		os.Exit(1)
	}
}

func selected(s scenario, only string) bool {
	if only == "" {
		return !s.manual
	}
	for o := range strings.SplitSeq(only, ",") {
		if strings.Contains(s.name, o) {
			return true
		}
	}
	return false
}

func (w *world) run(s scenario, unsafe string) {
	w.dir = filepath.Join("/results", strings.TrimPrefix(unsafe+"-", "-")+w.id+"-"+strings.ReplaceAll(s.name, " ", "-"))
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
		}
		for _, m := range w.meters {
			if m.tcpErr != nil {
				w.fail("%s to %s: TCP connection broke: %v", m.from.name, m.to.name, m.tcpErr)
			}
			m.close()
		}
		for _, n := range w.nodes {
			if n.agent != nil {
				out, _ := exec.Command("ip", "netns", "exec", w.ns(n.name), "wg", "show").CombinedOutput()
				w.logf("%s: %v\n%s", n.name, n.status(), out)
				n.killAgent()
			}
		}
	}()
	w.addNS("inet")
	s.run(w)
}
