package gateway

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"homegrown.tech/internal/garden"
)

func TestStorageWithoutControlPlane(t *testing.T) {
	const key = "certificates/ca/shop.example.com/shop.example.com.key"
	values := map[string][]byte{}
	var away bool
	calls := 0
	s := newStorage(Config{Dir: t.TempDir(), Certs: func(_ context.Context, q garden.CertRequest) (garden.CertResponse, error) {
		calls++
		if away {
			return garden.CertResponse{}, errors.New("away")
		}
		if q.Op == garden.CertStore {
			values[q.Key] = q.Value
		}
		v, ok := values[q.Key]
		return garden.CertResponse{Found: ok, Value: v, Keys: []garden.CertKey{{Key: q.Key, Size: int64(len(v))}}}, nil
	}})
	ctx := t.Context()
	if _, err := s.Load(ctx, key); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing key: %v", err)
	}
	if err := s.Store(ctx, key, []byte("private")); err != nil {
		t.Fatal(err)
	}
	away, calls = true, 0
	for range 5 {
		if b, err := s.Load(ctx, key); err != nil || string(b) != "private" {
			t.Fatalf("from the copy: %q %v", b, err)
		}
	}
	if calls != 1 {
		t.Errorf("asked %d times although the control plane is away", calls)
	}
	// This must not look as if there were no certificate, or the gateway would
	// request a new one.
	if _, err := s.Load(ctx, "certificates/ca/other/other.key"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a key without a copy: %v", err)
	}
	if err := s.Store(ctx, key, nil); err == nil {
		t.Error("stored without the control plane")
	}
}
