package workload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"homegrown.tech/internal/garden"
)

// Fake stands for containerd in the fault tests, where many servers share one
// kernel. A container is a file with the ID of the boot in which it started.
type Fake struct {
	Dir    string
	BootID func() string
}

func (f Fake) file(id string) string { return filepath.Join(f.Dir, id) }

func (f Fake) Prepare(context.Context) error { return os.MkdirAll(f.Dir, 0o700) }

func (f Fake) Network(netip.Prefix, int, []garden.Endpoint) error { return nil }

func (f Fake) List(context.Context) ([]string, error) {
	all, err := os.ReadDir(f.Dir)
	var ids []string
	for _, e := range all {
		ids = append(ids, e.Name())
	}
	return ids, err
}

func (f Fake) Fetch(ctx context.Context, _ string, _ *garden.Registry) error {
	pause(ctx, time.Second)
	return ctx.Err()
}

func (f Fake) Running(_ context.Context, id string) (bool, error) {
	b, err := os.ReadFile(f.file(id))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return string(b) == f.BootID(), err
}

func (f Fake) Start(_ context.Context, c Container) error {
	if c.Task { // runs for some seconds, and fails if the image says so
		code := 0
		if strings.Contains(c.Spec.Image, "broken") {
			code = 1
		}
		if err := os.WriteFile(f.end(c.ID), fmt.Appendf(nil, "%d %d", time.Now().Add(3*time.Second).UnixNano(), code), 0o600); err != nil {
			return err
		}
	}
	for path, dir := range c.Volumes {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, c.ID), []byte(path), 0o600); err != nil {
			return err
		}
	}
	return errors.Join(os.WriteFile(c.Log, []byte(strings.Join(c.Env, "\n")+"\n"), 0o600), os.WriteFile(f.file(c.ID), []byte(f.BootID()), 0o600))
}

func (f Fake) Wait(ctx context.Context, id string) (Exit, error) {
	for {
		var at int64
		var code int
		if b, err := os.ReadFile(f.end(id)); err == nil {
			if _, err := fmt.Sscan(string(b), &at, &code); err == nil && time.Now().UnixNano() > at {
				return Exit{code, fmt.Sprintf("it ended with code %d", code)}, nil
			}
		}
		if ok, _ := f.Running(ctx, id); !ok {
			return Exit{-1, "it ended"}, nil
		}
		pause(ctx, 200*time.Millisecond)
		if ctx.Err() != nil {
			return Exit{}, ctx.Err()
		}
	}
}

// answering holds the web servers of containers that listen on a port. They
// live in the agent, so that they pause when it stops.
var answering = struct {
	sync.Mutex
	all map[string]*http.Server
}{all: map[string]*http.Server{}}

func fakeAddress(do string, a string) error {
	out, err := exec.Command("ip", "addr", do, a+"/32", "dev", "lo").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// answer makes a container answer with its image and address.
func answer(c Container) error {
	answering.Lock()
	defer answering.Unlock()
	if answering.all[c.ID] != nil {
		return nil
	}
	if err := fakeAddress("replace", c.Address.String()); err != nil {
		return err
	}
	l, err := net.Listen("tcp", netip.AddrPortFrom(c.Address, uint16(c.Spec.Port)).String()) //nolint:gosec // checked on deploy
	if err != nil {
		return err
	}
	text := c.Spec.Image + " " + c.Address.String() + "\n"
	s := &http.Server{ReadHeaderTimeout: time.Second, Addr: c.Address.String(), Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, text)
	})}
	answering.all[c.ID] = s
	go func() { _ = s.Serve(l) }()
	return nil
}

func (f Fake) Remove(_ context.Context, id string, _ time.Duration) error {
	answering.Lock()
	if s := answering.all[id]; s != nil {
		_ = s.Close()
		_ = fakeAddress("del", s.Addr)
		delete(answering.all, id)
	}
	answering.Unlock()
	_ = os.Remove(f.end(id))
	if err := os.Remove(f.file(id)); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// end is the file that says when a task ends.
func (f Fake) end(id string) string { return filepath.Clean(f.Dir) + "-end-" + id }

func (f Fake) Disk(context.Context, string) (int64, error) { return 0, nil }

func (f Fake) Clean(context.Context, []string) error { return nil }

func (f Fake) Check(_ context.Context, c Container) error {
	if strings.Contains(c.Spec.Image, "broken") {
		return errors.New("nothing answers")
	}
	if c.Spec.Port > 0 {
		return answer(c)
	}
	return nil
}

// Find accepts every image.
func (f Fake) Find(_ context.Context, image string, _ *garden.Registry) (string, []string, error) {
	return image, []string{"amd64", "arm64"}, nil
}
