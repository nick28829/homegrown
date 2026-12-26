package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	pgData    = "/data/pg"
	pgConf    = "/data/postgresql.conf"
	pgHba     = "/data/pg_hba.conf"
	pgRun     = "/data/run"
	proxyAddr = "127.0.0.1:6432"
)

type Postgres struct {
	name   string
	others []string
}

func run(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", name, err, tail(string(out), 400))
	}
	return string(out), err
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[len(s)-n:]
	}
	return s
}

// WriteConfig keeps configuration outside the data directory, because
// pg_rewind and pg_basebackup copy the source's files into it.
func (p *Postgres) WriteConfig() error {
	quoted := make([]string, len(p.others))
	for i, o := range p.others {
		quoted[i] = `"` + o + `"`
	}
	sync := fmt.Sprintf("ANY 1 (%s)", strings.Join(quoted, ", "))
	if os.Getenv("PGHA_UNSAFE_ASYNC") != "" {
		sync = "" // proves that the test notices lost writes
	}
	conf := fmt.Sprintf(`
listen_addresses = '*'
hba_file = '%s'
unix_socket_directories = '/data/run'
hot_standby = on
wal_level = replica
max_wal_senders = 10
wal_keep_size = '512MB'
synchronous_commit = on
synchronous_standby_names = '%s'
primary_conninfo = 'host=127.0.0.1 port=6432 user=postgres application_name=%s sslmode=disable'
recovery_target_timeline = 'latest'
wal_receiver_timeout = '4s'
wal_sender_timeout = '4s'
wal_retrieve_retry_interval = '300ms'
restart_after_crash = off
shared_buffers = '64MB'
log_line_prefix = '%%m [%%b] '
`, pgHba, sync, p.name)
	if err := os.WriteFile(pgConf, []byte(conf), 0o600); err != nil {
		return err
	}
	// Prototype only: the test network is private.
	hba := "local all all trust\nhost all all all trust\nhost replication all all trust\n"
	return os.WriteFile(pgHba, []byte(hba), 0o600)
}

func (p *Postgres) Empty() bool {
	_, err := os.Stat(pgData + "/PG_VERSION")
	return err != nil
}

// postmasterPID returns the PID of our Postgres, or 0. A PID file left by a
// crash may name an unrelated process that got the same number after a reboot,
// so pg_ctl must never act on the file unchecked.
func postmasterPID() int {
	b, err := os.ReadFile(pgData + "/postmaster.pid")
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0]))
	if err != nil || pid <= 0 {
		return 0
	}
	proc := "/proc/" + strconv.Itoa(pid)
	comm, _ := os.ReadFile(proc + "/comm")
	cwd, _ := os.Readlink(proc + "/cwd")
	if strings.TrimSpace(string(comm)) != "postgres" || cwd != pgData {
		return 0
	}
	return pid
}

func (p *Postgres) Running() bool { return postmasterPID() != 0 }

func (p *Postgres) Query(timeout time.Duration, sql string, dest ...any) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c, err := pgx.Connect(ctx, "host="+pgRun+" user=postgres dbname=postgres")
	if err != nil {
		return err
	}
	defer c.Close(context.Background())
	return c.QueryRow(ctx, sql).Scan(dest...)
}

// StartStandby starts Postgres in recovery. There is deliberately no way to
// start it as a primary: every primary comes from a promotion.
func (p *Postgres) StartStandby() error {
	if !p.Running() {
		// Left over from a crash. The PIDs inside may be in use again, in
		// which case Postgres would refuse to start.
		_ = os.Remove(pgData + "/postmaster.pid")
		_ = os.RemoveAll(pgRun)
		if err := os.Mkdir(pgRun, 0o700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(pgData+"/standby.signal", nil, 0o600); err != nil {
		return err
	}
	_, err := run(10*time.Second, "pg_ctl", "start", "-W", "-D", pgData, "-l", "/data/postgres.log",
		"-o", "-c config_file="+pgConf)
	if err != nil {
		return err
	}
	for range 40 {
		var one int
		if err = p.Query(time.Second, "select 1", &one); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("not accepting connections yet: %w", err)
}

func (p *Postgres) Stop(mode string) {
	if !p.Running() {
		return
	}
	if _, err := run(8*time.Second, "pg_ctl", "stop", "-w", "-t", "6", "-m", mode, "-D", pgData); err != nil {
		killPostgres()
		time.Sleep(200 * time.Millisecond)
	}
}

func (p *Postgres) Status() (primary bool, lsn LSN, err error) {
	var s string
	err = p.Query(time.Second, `select not pg_is_in_recovery(), case when pg_is_in_recovery()
		then coalesce(pg_last_wal_replay_lsn(), '0/0') else pg_current_wal_flush_lsn() end::text`, &primary, &s)
	if err != nil {
		return
	}
	lsn, err = ParseLSN(s)
	return
}

// SettledLSN waits until everything in the local WAL has been replayed and
// returns the final position. The WAL proxy must be cut first. A confirmed
// commit is a complete record, so replaying the local WAL always reaches it.
func (p *Postgres) SettledLSN(timeout time.Duration) (LSN, error) {
	deadline := time.Now().Add(timeout)
	var last string
	stable := 0
	for time.Now().Before(deadline) {
		var lsn, event string
		var streaming int
		err := p.Query(time.Second, `select coalesce(pg_last_wal_replay_lsn(), '0/0')::text,
			coalesce((select wait_event from pg_stat_activity where backend_type = 'startup'), ''),
			(select count(*) from pg_stat_wal_receiver where status = 'streaming')`, &lsn, &event, &streaming)
		// The startup process only waits on these once local WAL is exhausted.
		idle := event == "RecoveryWalStream" || event == "RecoveryRetrieveRetryInterval"
		if err == nil && idle && streaming == 0 && lsn == last {
			if stable++; stable >= 4 {
				return ParseLSN(lsn)
			}
		} else {
			stable = 0
		}
		last = lsn
		time.Sleep(60 * time.Millisecond)
	}
	return 0, errors.New("local WAL did not settle in time")
}

func historyFile(tl int) string { return fmt.Sprintf("%s/pg_wal/%08X.history", pgData, tl) }

// Promote turns the standby into a primary on exactly the given timeline and
// returns where that timeline begins.
//
// Postgres picks the next number without a local history file, so two members
// promoted in isolation could both pick the same one, and pg_rewind would then
// see no divergence. Placeholders make it skip numbers used elsewhere.
func (p *Postgres) Promote(tl int) (LSN, error) {
	for i := 2; i < tl; i++ {
		if _, err := os.Stat(historyFile(i)); os.IsNotExist(err) {
			if err := os.WriteFile(historyFile(i), []byte("# used by another member\n"), 0o600); err != nil {
				return 0, err
			}
		}
	}
	var ok bool
	if err := p.Query(6*time.Second, "select pg_promote(true, 5)", &ok); err != nil || !ok {
		return 0, fmt.Errorf("promotion did not finish: %v", err)
	}
	var file string
	if err := p.Query(2*time.Second, "select pg_walfile_name(pg_current_wal_insert_lsn())", &file); err != nil {
		return 0, err
	}
	if want := fmt.Sprintf("%08X", tl); file[:8] != want {
		return 0, fmt.Errorf("promoted to timeline %s, expected %s", file[:8], want)
	}
	f, err := os.Open(historyFile(tl))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var sw LSN
	for sc := bufio.NewScanner(f); sc.Scan(); {
		if f := strings.Fields(sc.Text()); len(f) >= 2 && !strings.HasPrefix(f[0], "#") {
			if sw, err = ParseLSN(f[1]); err != nil {
				return 0, err
			}
		}
	}
	if sw == 0 {
		return 0, errors.New("no switch point in history file")
	}
	return sw, nil
}

func (p *Postgres) Rewind(host string) error {
	out, err := run(120*time.Second, "pg_rewind", "-D", pgData, "--config-file="+pgConf,
		"--source-server=host="+host+" user=postgres dbname=postgres connect_timeout=3")
	if err == nil && strings.Contains(out, "no rewind required") {
		return errors.New("pg_rewind sees no divergence, but we do")
	}
	return err
}

func (p *Postgres) Clone(host string) error {
	tmp := pgData + ".new"
	_ = os.RemoveAll(tmp)
	if _, err := run(300*time.Second, "pg_basebackup", "-D", tmp, "-X", "stream", "-c", "fast",
		"-d", "host="+host+" user=postgres connect_timeout=3"); err != nil {
		return err
	}
	if err := os.RemoveAll(pgData); err != nil {
		return err
	}
	return os.Rename(tmp, pgData)
}

func (p *Postgres) Init() error {
	if err := os.RemoveAll(pgData); err != nil {
		return err
	}
	_, err := run(60*time.Second, "initdb", "-D", pgData, "-U", "postgres", "-A", "trust", "--data-checksums")
	return err
}

func findBin() {
	if m, _ := filepath.Glob("/usr/lib/postgresql/*/bin"); len(m) > 0 {
		_ = os.Setenv("PATH", m[len(m)-1]+":"+os.Getenv("PATH"))
	} else {
		log.Print("no Debian-style Postgres directory, relying on PATH")
	}
}
