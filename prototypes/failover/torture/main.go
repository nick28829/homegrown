// Fault tester for the failover prototype.
//
// Workers insert unique rows into every node directly, not just the primary,
// so that a stale primary gets every chance to accept a write. Meanwhile
// faults are injected. After each round the tester heals the cluster and
// checks that no confirmed row is missing.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var nodes = []string{"n1", "n2", "n3"}

var (
	cluster = flag.Int("cluster", 1, "which test cluster to use, 1-9")
	of      = flag.Int("of", 1, "split the faults over this many clusters")
)

func dsn(n string) string {
	return fmt.Sprintf("host=127.0.0.1 port=15%d3%s user=postgres dbname=postgres sslmode=disable connect_timeout=2", *cluster, n[1:])
}

type ack struct {
	id         int64
	node, tl   string
	start, end time.Time
}

type recorder struct {
	mu      sync.Mutex
	acks    []ack
	unknown int
}

func (r *recorder) since(t time.Time) (first *ack, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.acks {
		if a := &r.acks[i]; a.start.After(t) {
			n++
			if first == nil || a.end.Before(first.end) {
				first = a
			}
		}
	}
	return
}

func (r *recorder) confirmedElsewhere(p string, t time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.acks) - 1; i >= 0 && r.acks[i].end.After(t); i-- {
		if r.acks[i].node != p {
			return true
		}
	}
	return false
}

var nextID atomic.Int64

func worker(ctx context.Context, node string, r *recorder) {
	for ctx.Err() == nil {
		func() {
			var warned atomic.Bool
			cfg, err := pgx.ParseConfig(dsn(node))
			if err != nil {
				log.Fatal(err)
			}
			cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
				if strings.Contains(n.Message, "synchronous replication") {
					warned.Store(true) // committed locally only, not a confirmation
				}
			}
			cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			c, err := pgx.ConnectConfig(cctx, cfg)
			if err != nil {
				return
			}
			defer c.Close(context.Background())
			var tl string
			if c.QueryRow(cctx, "select substr(pg_walfile_name(pg_current_wal_insert_lsn()),1,8)").Scan(&tl) != nil {
				return // standby
			}
			for ctx.Err() == nil {
				id := nextID.Add(1)
				wctx, cancel := context.WithTimeout(ctx, 4*time.Second)
				start := time.Now()
				warned.Store(false)
				_, err := c.Exec(wctx, "insert into t(id, node) values ($1, $2)", id, node)
				end := time.Now()
				cancel()
				r.mu.Lock()
				if err == nil && !warned.Load() {
					r.acks = append(r.acks, ack{id, node, tl, start, end})
				} else {
					r.unknown++
				}
				r.mu.Unlock()
				if err != nil {
					return
				}
				time.Sleep(15 * time.Millisecond)
			}
		}()
		// Slow enough that closed connections do not use up the host's ports.
		time.Sleep(500 * time.Millisecond)
	}
}

func sh(args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
	if err != nil {
		log.Printf("  (%s: %v %s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func ctr(n string) string { return fmt.Sprintf("pgha-proto%d-%s-1", *cluster, n) }

func in(n, script string) string {
	return sh("docker", "exec", "-u", "root", ctr(n), "bash", "-c", script)
}

// block drops packets arriving at node "at" from node "from".
func block(at, from string) {
	in(at, fmt.Sprintf("iptables -A INPUT -s $(getent hosts %s | cut -d' ' -f1) -j DROP", from))
}

func cutBoth(a, b string) { block(a, b); block(b, a) }

func others(n string) []string {
	return slices.DeleteFunc(slices.Clone(nodes), func(o string) bool { return o == n })
}

func primaryNode() string {
	for _, n := range nodes {
		if ok, err := scalar[bool](n, "select not pg_is_in_recovery()"); err == nil && ok {
			return n
		}
	}
	return ""
}

func scalar[T any](node, sql string) (v T, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, dsn(node))
	if err != nil {
		return v, err
	}
	defer c.Close(context.Background())
	err = c.QueryRow(ctx, sql).Scan(&v)
	return v, err
}

type fault struct {
	name string
	// failover is true if another node must take over while the fault lasts.
	failover bool
	inject   func(p, a, b string) // p is the primary
	heal     func(p, a, b string)
}

func none(p, a, b string) {}

var faults = []fault{
	{"kill primary server", true,
		func(p, a, b string) { sh("docker", "kill", ctr(p)) }, func(p, a, b string) { sh("docker", "start", ctr(p)) }},
	{"isolate primary", true,
		func(p, a, b string) { cutBoth(p, a); cutBoth(p, b) }, none},
	{"primary can send but not receive", true,
		func(p, a, b string) { block(p, a); block(p, b) }, none},
	{"primary can receive but not send", true,
		func(p, a, b string) { block(a, p); block(b, p) }, none},
	{"freeze primary server", true,
		func(p, a, b string) { sh("docker", "pause", ctr(p)) }, func(p, a, b string) { sh("docker", "unpause", ctr(p)) }},
	{"freeze only the agent on the primary", true,
		func(p, a, b string) { in(p, "pkill -STOP -f 'pgha agent'") }, func(p, a, b string) { in(p, "pkill -CONT -f 'pgha agent'") }},
	{"one replica lags, then kill primary", true,
		func(p, a, b string) {
			cutBoth(p, a) // from now on, only b confirms writes
			time.Sleep(3 * time.Second)
			sh("docker", "kill", ctr(p))
		}, func(p, a, b string) { sh("docker", "start", ctr(p)) }},
	{"kill Postgres on the primary", false,
		func(p, a, b string) { in(p, "pkill -9 -x postgres") }, none},
	{"kill the agent on the primary", false,
		func(p, a, b string) { in(p, "pkill -9 -f 'pgha agent'") }, none},
	{"cut one replica from the primary only", false,
		func(p, a, b string) { cutBoth(p, a) }, none},
	{"isolate one replica", false,
		func(p, a, b string) { cutBoth(a, p); cutBoth(a, b) }, none},
	{"cut the replicas from each other", false,
		func(p, a, b string) { cutBoth(a, b) }, none},
	{"kill both replicas", false,
		func(p, a, b string) { sh("docker", "kill", ctr(a), ctr(b)) }, func(p, a, b string) { sh("docker", "start", ctr(a), ctr(b)) }},
	{"kill primary and one replica", false,
		func(p, a, b string) { sh("docker", "kill", ctr(p), ctr(a)) }, func(p, a, b string) { sh("docker", "start", ctr(a), ctr(p)) }},
	{"kill all servers", false,
		func(p, a, b string) { sh("docker", "kill", ctr(p), ctr(a), ctr(b)) },
		func(p, a, b string) { sh("docker", "start", ctr(b), ctr(p), ctr(a)) }},
	{"stop etcd majority", false,
		func(p, a, b string) { in(a, "pkill -STOP -x etcd"); in(b, "pkill -STOP -x etcd") },
		func(p, a, b string) { in(a, "pkill -CONT -x etcd"); in(b, "pkill -CONT -x etcd") }},
	{"isolate primary, then kill the new one", false,
		func(p, a, b string) {
			cutBoth(p, a)
			cutBoth(p, b)
			for range 40 {
				time.Sleep(500 * time.Millisecond)
				for _, n := range []string{a, b} {
					if ok, err := scalar[bool](n, "select not pg_is_in_recovery()"); err == nil && ok {
						time.Sleep(rand.N(1500 * time.Millisecond))
						sh("docker", "kill", ctr(n))
						return
					}
				}
			}
		}, func(p, a, b string) {
			for _, n := range nodes {
				sh("docker", "start", ctr(n))
			}
		}},
}

func healNetwork() {
	for _, n := range nodes {
		in(n, "iptables -F INPUT")
	}
}

// waitHealthy waits for a primary streaming to both replicas.
func waitHealthy(limit time.Duration) (string, error) {
	end := time.Now().Add(limit)
	for time.Now().Before(end) {
		if p := primaryNode(); p != "" {
			n, err := scalar[int](p, "select count(*) from pg_stat_replication where state = 'streaming' and application_name like 'n_'")
			if err == nil && n == 2 {
				return p, nil
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	return "", fmt.Errorf("no healthy 3-node cluster within %v", limit)
}

func missing(node string, acks []ack) ([]ack, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, dsn(node))
	if err != nil {
		return nil, err
	}
	defer c.Close(context.Background())
	rows, err := c.Query(ctx, "select id from t")
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	have := make(map[int64]bool, len(ids))
	for _, id := range ids {
		have[id] = true
	}
	var out []ack
	for _, a := range acks {
		if !have[a.id] {
			out = append(out, a)
		}
	}
	return out, nil
}

// splitBrain finds writes confirmed on an old timeline that began after a
// newer timeline had already confirmed one.
func splitBrain(acks []ack) (n int) {
	first := map[string]time.Time{}
	for _, a := range acks {
		if t, ok := first[a.tl]; !ok || a.end.Before(t) {
			first[a.tl] = a.end
		}
	}
	for _, a := range acks {
		for tl, t := range first {
			if tl > a.tl && a.start.After(t) {
				n++
				break
			}
		}
	}
	return
}

func main() {
	rounds := flag.Int("rounds", 20, "number of faults to inject")
	seed := flag.Uint64("seed", 1, "random seed")
	only := flag.String("only", "", "only faults whose name contains this")
	flag.Parse()
	log.SetFlags(log.Ltime)
	rng := rand.New(rand.NewPCG(*seed, 0))
	pool := slices.DeleteFunc(slices.Clone(faults), func(f fault) bool { return !strings.Contains(f.name, *only) })

	if *of > 1 {
		var mine []fault
		for i, f := range pool {
			if i%*of == *cluster-1 {
				mine = append(mine, f)
			}
		}
		pool = mine
	}

	p, err := waitHealthy(90 * time.Second)
	if err != nil {
		log.Fatal(err)
	}
	if err := exec1(p, "create table if not exists t(id bigint primary key, node text, at timestamptz default clock_timestamp())"); err != nil {
		log.Fatal(err)
	}
	r := &recorder{}
	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, n := range nodes {
		for range 4 {
			wg.Go(func() { worker(ctx, n, r) })
		}
	}
	time.Sleep(2 * time.Second)

	failed := 0
	outage := map[string][]time.Duration{}
	var order []int
	for i := range *rounds {
		if len(order) == 0 { // every fault once per pass, in random order
			order = rng.Perm(len(pool))
		}
		f := pool[order[0]]
		order = order[1:]
		o := others(p)
		rng.Shuffle(2, func(i, j int) { o[i], o[j] = o[j], o[i] })
		// Short faults test interrupted elections, long ones completed ones.
		hold := time.Duration(rng.Int64N(int64(18 * time.Second)))
		start := time.Now()
		f.inject(p, o[0], o[1])
		injected := time.Now()
		if f.failover { // wait for the takeover, then heal at a random moment
			for time.Since(injected) < 30*time.Second && !r.confirmedElsewhere(p, start) {
				time.Sleep(100 * time.Millisecond)
			}
			hold = time.Duration(rng.Int64N(int64(3 * time.Second)))
		}
		time.Sleep(hold)
		hold = time.Since(injected)
		first, during := r.since(injected)
		note := ""
		if f.failover {
			// Measured from the end of injection to the first write confirmed by another node.
			r.mu.Lock()
			first = nil
			for i := range r.acks {
				if a := &r.acks[i]; a.node != p && a.end.After(start) && (first == nil || a.end.Before(first.end)) {
					first = a
				}
			}
			r.mu.Unlock()
			if first == nil {
				note = "NO FAILOVER while the fault lasted"
				failed++
			} else {
				d := first.end.Sub(start)
				outage[f.name] = append(outage[f.name], d)
				note = fmt.Sprintf("new primary %s after %.1fs", first.node, d.Seconds())
			}
		}
		etcdFault := f.name == "stop etcd majority"
		if etcdFault {
			time.Sleep(4 * time.Second)
			if _, n := r.since(time.Now().Add(-2 * time.Second)); n == 0 {
				note = "WRITES STOPPED although all members are connected"
				failed++
			}
		}
		f.heal(p, o[0], o[1])
		if etcdFault {
			time.Sleep(5 * time.Second)
			if _, n := r.since(time.Now().Add(-4500 * time.Millisecond)); n < 300 {
				note = fmt.Sprintf("NEEDLESS INTERRUPTION after etcd came back (%d writes)", n)
				failed++
			}
		}
		healNetwork()
		healed := time.Now()
		np, err := waitHealthy(60 * time.Second)
		if err != nil {
			log.Printf("round %d: %s: STUCK: %v", i+1, f.name, err)
			failed++
			break
		}
		time.Sleep(time.Second)
		r.mu.Lock()
		acks := slices.Clone(r.acks)
		r.mu.Unlock()
		lost, err := missing(np, acks)
		if err != nil {
			log.Printf("round %d: check failed: %v", i+1, err)
			failed++
		}
		sb := splitBrain(acks)
		log.Printf("round %2d: %-40s held %4.1fs, %4d writes meanwhile, healthy %4.1fs after healing, primary %s, lost %d, split-brain %d %s",
			i+1, f.name, hold.Seconds(), during, time.Since(healed).Seconds()-1, np, len(lost), sb, note)
		if len(lost) > 0 || sb > 0 {
			for _, a := range lost[:min(5, len(lost))] {
				log.Printf("   lost: id %d, confirmed by %s on timeline %s", a.id, a.node, a.tl)
			}
			failed++
			break
		}
		p = np
	}

	stop()
	wg.Wait()
	log.Printf("final check on all nodes")
	if p, err := waitHealthy(60 * time.Second); err != nil {
		log.Print(err)
		failed++
	} else {
		target, _ := scalar[string](p, "select pg_current_wal_lsn()::text")
		sums := map[string]bool{}
		for _, n := range nodes {
			for range 100 {
				ok, _ := scalar[bool](n, "select pg_is_in_recovery() is false or pg_last_wal_replay_lsn() >= '"+target+"'")
				if ok {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			lost, err := missing(n, r.acks)
			sum, err2 := scalar[string](n, "select count(*) || ' rows, checksum ' || md5(string_agg(id::text, ',' order by id)) from t")
			log.Printf("  %s: %s, lost %d %v %v", n, sum, len(lost), err, err2)
			sums[sum] = true
			if len(lost) > 0 || err != nil || err2 != nil {
				failed++
			}
		}
		if len(sums) != 1 {
			log.Print("  nodes DIFFER")
			failed++
		}
	}
	log.Printf("confirmed writes: %d, unconfirmed: %d", len(r.acks), r.unknown)
	for name, ds := range outage {
		slices.Sort(ds)
		log.Printf("time to new primary, %-38s median %.1fs, worst %.1fs (n=%d)", name+":", ds[len(ds)/2].Seconds(), ds[len(ds)-1].Seconds(), len(ds))
	}
	if failed > 0 {
		log.Printf("FAILED: %d problem(s)", failed)
		os.Exit(1)
	}
	log.Print("PASSED")
}

func exec1(node, sql string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, dsn(node))
	if err != nil {
		return err
	}
	defer c.Close(context.Background())
	_, err = c.Exec(ctx, sql)
	return err
}
