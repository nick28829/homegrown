package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// server is the address of the internet's DNS and certificate authority.
const server = "8.0.0.1"

// internet starts a DNS server and an authority whose certificates are valid
// for some seconds. It comes before the servers, which must know it.
func (w *world) internet(validity int) {
	dir := filepath.Join("/work", w.id, "internet")
	must(os.MkdirAll(dir, 0o755))
	config := fmt.Sprintf(`{"pebble": {"listenAddress": "%[1]s:14000", "managementListenAddress": "%[1]s:15000",
"certificate": "/pebble/certs/localhost/cert.pem", "privateKey": "/pebble/certs/localhost/key.pem",
"httpPort": 80, "tlsPort": 443, "ocspResponderURL": "", "externalAccountBindingRequired": false,
"retryAfter": {"authz": 1, "order": 1},
"profiles": {"default": {"description": "test", "validityPeriod": %[2]d}}}}`, server, validity)
	must(os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600))
	w.sh("inet", "ip addr add "+server+"/32 dev lo")
	w.tool("dns", "/pebble/dns", "-dnsserver", server+":53", "-management", server+":8055", "-defaultIPv4", "", "-defaultIPv6", "",
		"-http01", "", "-https01", "", "-tlsalpn01", "", "-doh", "")
	w.tool("pebble", "/pebble/pebble", "-config", filepath.Join(dir, "config.json"), "-dnsserver", server+":53")
	w.within("the authority works", 10*time.Second, func() bool {
		out, err := exec.Command("ip", "netns", "exec", w.ns("inet"), "curl", "-sfk", "https://"+server+":15000/roots/0").Output()
		return err == nil && os.WriteFile(w.roots(), out, 0o600) == nil
	})
}

func (w *world) roots() string { return filepath.Join("/work", w.id, "internet", "roots.pem") }

func (w *world) tool(name, program string, args ...string) {
	out, err := os.Create(filepath.Join(w.dir, name+".log"))
	must(err)
	defer func() { _ = out.Close() }()
	c := exec.Command("ip", append([]string{"netns", "exec", w.ns("inet"), program}, args...)...)
	c.Env = append(os.Environ(), "PEBBLE_VA_NOSLEEP=1")
	c.Stdout, c.Stderr = out, out
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	must(c.Start())
	w.tools = append(w.tools, c)
}

// online lets a server use the DNS server and the authority.
func (n *node) online() *node {
	etc := filepath.Join("/etc/netns", n.w.ns(n.name))
	must(os.MkdirAll(etc, 0o755))
	must(os.WriteFile(filepath.Join(etc, "resolv.conf"), []byte("nameserver "+server+"\noptions timeout:1 attempts:2\n"), 0o644))
	must(os.WriteFile(filepath.Join(etc, "hosts"), []byte("127.0.0.1 localhost\n"+server+" pebble\n"), 0o644))
	must(os.WriteFile(n.dir("host/acme-url"), []byte("https://pebble:14000/dir"), 0o600))
	root, err := os.ReadFile("/pebble/certs/pebble.minica.pem")
	must(err)
	must(os.WriteFile(n.dir("host/acme-root.pem"), root, 0o600))
	return n
}

// record sets the DNS record of a domain.
func (w *world) record(domain string, addresses ...string) {
	raw, err := json.Marshal(map[string]any{"host": domain + ".", "addresses": addresses})
	must(err)
	w.sh("inet", fmt.Sprintf("curl -sf http://%s:8055/clear-a -d '%s' || true\ncurl -sf http://%s:8055/add-a -d '%s'", server, raw, server, raw))
}

// visit requests a page over HTTPS from one gateway and checks the certificate.
func (w *world) visit(domain, gateway string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "ip", "netns", "exec", w.ns("inet"), "curl", "-sS", "-m", "8", "--cacert", w.roots(),
		"--resolve", domain+":443:"+gateway, "-w", "\n%{http_code}", "https://"+domain+"/")
	out, err := c.CombinedOutput()
	f := strings.Split(strings.TrimSpace(string(out)), "\n")
	text, code := f[0], f[len(f)-1]
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	if code != "200" {
		return "", errors.New(text + " " + code)
	}
	return text, nil
}

// visitors request a page all the time until the returned function is called,
// which returns how many requests there were and which failed.
func (w *world) visitors(domain, gateway string) func() (int, []string) {
	done, result := make(chan struct{}), make(chan struct{})
	count := 0
	var failed []string
	go func() {
		defer close(result)
		for {
			count++
			at := time.Since(w.start).Seconds()
			if _, err := w.visit(domain, gateway); err != nil {
				w.logf("a request at %.1f failed: %v", at, err)
				failed = append(failed, err.Error())
			}
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	return func() (int, []string) { close(done); <-result; return count, failed }
}

// domainSays waits until the state of a domain contains a text. "works" stands
// for a domain that is ready.
func (w *world) domainSays(ask *node, domain, text string, limit time.Duration) time.Duration {
	return w.within(domain+": "+text, limit, func() bool {
		for _, a := range apps(ask) {
			for _, d := range a.Routes {
				if d.Name == domain && (d.Ready && text == "works" || strings.Contains(d.Message, text)) {
					return true
				}
			}
		}
		return false
	})
}

func (w *world) serial(domain, gateway string) string {
	out, err := exec.Command("ip", "netns", "exec", w.ns("inet"), "curl", "-sS", "-m", "8", "--cacert", w.roots(), "-o", "/dev/null",
		"--resolve", domain+":443:"+gateway, "-w", "%{certs}", "https://"+domain+"/").CombinedOutput()
	if err != nil {
		must(fmt.Errorf("%w: %s", err, out))
	}
	for l := range strings.Lines(string(out)) {
		if s, ok := strings.CutPrefix(l, "Serial Number:"); ok {
			return strings.TrimSpace(s)
		}
	}
	must(errors.New("no certificate"))
	return ""
}

const (
	domain = "shop.example.com"
	one    = "5.0.0.1"
	two    = "5.0.0.2"
)

func https(w *world) {
	w.internet(90 * 24 * 3600)
	a, b, home := w.vm("vm1", 1).online(), w.vm("vm2", 2).online(), w.home("home", 1).online()
	a.init()
	b.join(a)
	home.join(a)
	w.settle(a, 60*time.Second, "vm1", "vm2", "home")
	deploy := func(image string) {
		_, err := a.cli("deploy", "web", "--image", image, "--port", "8080", "--replicas", "3", "--domain", domain)
		must(err)
	}
	deploy("v1")
	w.domainSays(a, domain, "no server is a gateway", 5*time.Second)
	for _, n := range []*node{a, b} {
		_, err := a.cli("gateway", "add", n.name)
		must(err)
	}
	w.domainSays(a, domain, "DNS", 30*time.Second)
	w.record(domain, "9.9.9.9")
	w.domainSays(a, domain, "It must lead to 5.0.0.1 and 5.0.0.2", 60*time.Second)
	w.record(domain, one, two)
	d := w.domainSays(a, domain, "works", 90*time.Second)
	w.fact("certificate %.0fs after the DNS record", d.Seconds())
	w.ready(a, "web", "v1", 3, 60*time.Second)
	for _, g := range []string{one, two} {
		w.within("the app answers through "+g, 30*time.Second, func() bool {
			text, err := w.visit(domain, g)
			return err == nil && strings.HasPrefix(text, "v1 ")
		})
	}
	if x, y := w.serial(domain, one), w.serial(domain, two); x != y {
		w.fail("the gateways use different certificates: %s %s", x, y)
	}
	w.sh("inet", `test "$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' --resolve `+domain+`:80:5.0.0.1 'http://`+domain+`/x?y')" = '308 https://`+domain+`/x?y'
test "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: other.example.com' http://5.0.0.1/)" = 404`)

	stop := w.visitors(domain, one)
	deploy("v2")
	w.ready(a, "web", "v2", 3, 90*time.Second)
	time.Sleep(8 * time.Second)
	n, failed := stop()
	w.fact("update: %d of %d requests failed", len(failed), n)
	if len(failed) > 0 {
		w.fail("requests failed during the update: %s", failed[0])
	}

	// A server disappears without a trace.
	stop = w.visitors(domain, one)
	w.sh("vm2", "ip link set up0 down")
	b.crash()
	time.Sleep(35 * time.Second)
	n, failed = stop()
	w.fact("lost server: %d of %d requests failed", len(failed), n)
	if len(failed) > 1 {
		w.fail("too many requests failed with a lost server: %s", failed[0])
	}

	// Without a control plane, even a restarted agent keeps the site online.
	home.crash()
	a.stopAgent(syscall.SIGTERM)
	a.startAgent()
	d = w.within("the last server answers on its own", 30*time.Second, func() bool {
		text, err := w.visit(domain, one)
		return err == nil && strings.HasPrefix(text, "v2 ")
	})
	w.fact("alone after %.0fs", d.Seconds())
}

func renew(w *world) {
	w.internet(120) // renewed when 50 s are left
	a, b := w.vm("vm1", 1).online(), w.vm("vm2", 2).online()
	for _, n := range []*node{a, b} {
		must(os.WriteFile(n.dir("host/acme-short-lived"), nil, 0o600))
	}
	a.init()
	b.join(a)
	w.record(domain, one, two)
	for _, n := range []*node{a, b} {
		_, err := a.cli("gateway", "add", n.name)
		must(err)
	}
	_, err := a.cli("deploy", "web", "--image", "v1", "--port", "8080", "--domain", domain)
	must(err)
	w.domainSays(a, domain, "works", 60*time.Second)
	w.ready(a, "web", "v1", 1, 30*time.Second)
	w.within("both gateways answer", 30*time.Second, func() bool {
		_, err1 := w.visit(domain, one)
		_, err2 := w.visit(domain, two)
		return err1 == nil && err2 == nil
	})
	first := w.serial(domain, one)
	stop := w.visitors(domain, two)
	d := w.within("both gateways have the next certificate", 110*time.Second, func() bool {
		x, y := w.serial(domain, one), w.serial(domain, two)
		return x != first && x == y
	})
	n, failed := stop()
	w.fact("renewed after %.0fs, %d of %d requests failed", d.Seconds(), len(failed), n)
	if len(failed) > 0 {
		w.fail("requests failed during the renewal: %s", failed[0])
	}
}

func people(w *world) {
	const cloud, password = "cloud.example.com", "correct horse battery"
	w.internet(90 * 24 * 3600)
	a, b, home := w.vm("vm1", 1).online(), w.vm("vm2", 2).online(), w.home("home", 1).online()
	anna, ben, ci := w.home("anna", 5).online(), w.home("ben", 6).online(), w.home("ci", 7).online()
	a.init()
	b.join(a)
	home.join(a)
	w.settle(a, 60*time.Second, "vm1", "vm2", "home")
	ok := func(n *node, args ...string) string {
		out, err := n.cli(args...)
		if err != nil {
			w.fail("%v", err)
		}
		return strings.TrimSpace(out)
	}
	refused := func(n *node, text string, args ...string) {
		if _, err := n.cli(args...); err == nil || !strings.Contains(err.Error(), text) {
			w.fail("%s: homegrown %v should be refused with %q, not: %v", n.name, args, text, err)
		}
	}
	accept := func(n *node, invitation string) {
		_, err := n.typed(password+"\n", strings.Fields(invitation)[1:]...)
		must(err)
	}
	refused(anna, "homegrown does not run on this server", "apps")
	accept(anna, ok(a, "user", "add", "anna", "--operator"))
	accept(ben, ok(anna, "user", "add", "ben"))
	ok(anna, "project", "add", "shop")
	refused(ben, "you need the role developer", "deploy", "web", "--project", "shop", "--image", "v1")
	ok(anna, "project", "grant", "shop", "ben", "developer")
	ok(ben, "deploy", "web", "--project", "shop", "--image", "v1", "--env", "KEY=hush")
	refused(ben, "only operators", "status")
	refused(ben, "you need the role admin", "machine", "add", "ci", "--project", "shop")
	ci.token = ok(anna, "machine", "add", "ci", "--project", "shop", "--role", "viewer")
	if out := ok(ci, "apps", "--json"); !strings.Contains(out, `"KEY"`) || strings.Contains(out, "hush") {
		w.fail("the viewer sees: %s", out)
	}
	refused(ci, "you need the role developer", "delete", "web", "--project", "shop")

	// From anywhere also means: through whichever server is left.
	st, err := a.status()
	must(err)
	leader := map[int]*node{1: a, 2: b, 3: home}[st.Leader]
	leader.crash()
	d := w.within("anna can change something", 30*time.Second, func() bool {
		_, err := anna.cli("project", "grant", "shop", "anna", "viewer")
		return err == nil
	})
	w.fact("commands work %.0fs after losing the leader", d.Seconds())
	leader.powerOn()
	w.settle(anna, 60*time.Second, "vm1", "vm2", "home")

	ok(anna, "gateway", "add", "vm1")
	w.record(cloud, one)
	ok(anna, "domain", cloud)
	w.within("the garden's domain works", 90*time.Second, func() bool {
		_, err := w.visit(cloud, one)
		return err != nil && strings.Contains(err.Error(), "404") // there is no page yet
	})
	// The programs of the test do not trust the test authority by default.
	must(os.WriteFile("/etc/netns/"+w.ns("ben")+"/roots.pem", mustRead(w.roots()), 0o644))
	ben.env = []string{"SSL_CERT_FILE=/etc/netns/" + w.ns("ben") + "/roots.pem"}
	ok(ben, "logout")
	if _, err := ben.typed("wrong password\n", "login", cloud, "--name", "ben"); err == nil || !strings.Contains(err.Error(), "is wrong") {
		w.fail("a wrong password: %v", err)
	}
	_, err = ben.typed(password+"\n", "login", cloud, "--name", "ben")
	must(err)
	if out := ok(ben, "whoami"); out != "ben\ndeveloper in shop" {
		w.fail("ben is: %s", out)
	}
	ok(ben, "delete", "web", "--project", "shop")
	ok(anna, "user", "remove", "ben")
	refused(ben, "not signed in", "apps")
	log := ok(anna, "audit")
	for _, want := range []string{"anna .*add user .*ben", "ben .*deploy app .*shop .*web", "ben .*delete app", "root on vm1 .*add operator .*anna"} {
		if !matches(want, log) {
			w.fail("the audit log lacks %q:\n%s", want, log)
		}
	}
}

func mustRead(name string) []byte {
	b, err := os.ReadFile(name)
	must(err)
	return b
}

func matches(pattern, text string) bool { return regexp.MustCompile(pattern).MatchString(text) }
