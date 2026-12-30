package control

import (
	"bytes"
	"context"
	"os"
	"testing"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
)

func testSecrets(t *testing.T, s *Server, people map[string]person) {
	ctx := t.Context()
	dev := people[develop]
	const url = "/api/v1/projects/shop/secrets/"
	app := garden.App{Replicas: 1, Spec: garden.Spec{Image: "ghcr.io/acme/shop", MemoryMB: 64, Secrets: map[string]garden.SecretRef{"KEY": {Name: "key"}}}}
	if code := dev.call("PUT", "/api/v1/projects/shop/apps/api", app, nil); code != 400 {
		t.Errorf("deployed with a missing secret: %d", code)
	}
	dev.must("PUT", url+"key", "first-value", nil)
	dev.must("PUT", "/api/v1/projects/shop/apps/api", app, nil)
	stored := func() garden.App {
		var a garden.App
		if err := s.get(ctx, keyApps+"shop/api", &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	one := stored()
	dev.must("PUT", url+"key", "first-value", nil)
	if stored().Spec.Version() != one.Spec.Version() {
		t.Error("the same value starts containers again")
	}
	dev.must("PUT", url+"key", "second-value", nil)
	two := stored()
	if two.Spec.Version() == one.Spec.Version() {
		t.Error("a new value does not start containers again")
	}
	dev.must("PUT", "/api/v1/projects/shop/registries/ghcr.io", garden.Registry{User: "acme", Password: "token-value"}, nil)

	// A container of the version before still gets its value.
	v := garden.View{Replicas: []garden.Replica{{Project: "shop", Spec: one.Spec}, {Project: "shop", Spec: two.Spec}, {Project: "bank", Spec: two.Spec}}}
	if err := s.confide(ctx, &v); err != nil {
		t.Fatal(err)
	}
	if a, b := v.Secrets[garden.SecretKey("shop", one.Spec.Secrets["KEY"])], v.Secrets[garden.SecretKey("shop", two.Spec.Secrets["KEY"])]; a != "first-value" || b != "second-value" || len(v.Secrets) != 2 {
		t.Errorf("secrets: %v", v.Secrets)
	}
	if r := v.Registries; len(r) != 1 || r["shop/ghcr.io"].Password != "token-value" {
		t.Errorf("logins: %v", r)
	}

	// Nothing in etcd or in an answer reveals a value.
	r, err := s.db.Get(ctx, "/", clientv3.WithPrefix())
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range r.Kvs {
		for _, value := range []string{"first-value", "second-value", "token-value"} {
			if bytes.Contains(kv.Value, []byte(value)) {
				t.Errorf("%s contains a secret", kv.Key)
			}
		}
	}
	var secrets []garden.SecretStatus
	people[viewer].must("GET", url[:len(url)-1], nil, &secrets)
	if len(secrets) != 1 || secrets[0].Apps[0] != "api" {
		t.Errorf("list: %+v", secrets)
	}
	var logins []garden.Registry
	people[viewer].must("GET", "/api/v1/projects/shop/registries", nil, &logins)
	if len(logins) != 1 || logins[0].Password != "" {
		t.Errorf("list: %+v", logins)
	}
	// A value cannot be moved to where someone else could use it.
	var x storedSecret
	if err := s.get(ctx, keySecrets+"shop/key", &x); err != nil {
		t.Fatal(err)
	}
	if _, err := s.vault.open(keySecrets+"bank/key", x.Versions[0].Data); err == nil {
		t.Error("a secret works in another project")
	}
	if code := dev.call("DELETE", url+"key", nil, nil); code != 409 {
		t.Errorf("deleted a secret in use: %d", code)
	}
	dev.must("DELETE", "/api/v1/projects/shop/apps/api", nil, nil)
	dev.must("DELETE", url+"key", nil, nil)
	dev.must("DELETE", "/api/v1/projects/shop/registries/ghcr.io", nil, nil)
}

func TestVault(t *testing.T) {
	s := testServer(t)
	key, err := s.vault.get()
	if err != nil {
		t.Fatal(err)
	}
	again := func(file []byte, fetch []byte) error {
		s.vault.key = nil
		_ = os.Remove(s.cfg.VaultFile)
		if file != nil {
			if err := os.WriteFile(s.cfg.VaultFile, file, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s.cfg.FetchKey = func(context.Context) ([]byte, error) { return fetch, nil }
		return s.unlock(t.Context())
	}
	wrong := bytes.Repeat([]byte{1}, vaultKeySize)
	if err := again(key, nil); err != nil {
		t.Errorf("own file: %v", err)
	}
	if err := again(wrong, key); err != nil {
		t.Errorf("from another server: %v", err)
	}
	if b, _ := os.ReadFile(s.cfg.VaultFile); !bytes.Equal(b, key) {
		t.Error("the key was not stored")
	}
	if err := again(nil, wrong); err == nil {
		t.Error("a wrong key was accepted")
	}
}
