package workload

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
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

func (f Fake) Fetch(ctx context.Context, _ garden.Spec) error {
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
	return os.WriteFile(f.file(c.ID), []byte(f.BootID()), 0o600)
}

func (f Fake) Wait(ctx context.Context, id string) (string, error) {
	for {
		if ok, _ := f.Running(ctx, id); !ok {
			return "it ended", nil
		}
		pause(ctx, 200*time.Millisecond)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
}

func (f Fake) Remove(_ context.Context, id string, _ time.Duration) error {
	if err := os.Remove(f.file(id)); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (f Fake) Clean(context.Context, []string) error { return nil }

func (f Fake) Check(_ context.Context, c Container) error {
	if strings.Contains(c.Spec.Image, "broken") {
		return errors.New("nothing answers")
	}
	return nil
}

// Find accepts every image.
func (f Fake) Find(_ context.Context, image string) (string, []string, error) {
	return image, []string{"amd64", "arm64"}, nil
}
