package control

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"sync"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/system"
)

// keyVault holds the fingerprint of the key that encrypts secrets. The key
// itself is a file on the servers of the control plane, so that etcd's data
// alone does not reveal secrets.
const keyVault = "/vault"

const vaultKeySize = 32

type vault struct {
	mu  sync.Mutex
	key []byte
}

func (v *vault) get() ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return nil, failure{503, "this server does not have the key for secrets yet, try again in a moment"}
	}
	return v.key, nil
}

func (v *vault) gcm() (cipher.AEAD, error) {
	key, err := v.get()
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// seal encrypts a value for one place, so that it cannot be moved to another.
func (v *vault) seal(place string, value []byte) ([]byte, error) {
	g, err := v.gcm()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce) // never fails
	return g.Seal(nonce, nonce, value, []byte(place)), nil
}

func (v *vault) open(place string, sealed []byte) ([]byte, error) {
	g, err := v.gcm()
	if err != nil {
		return nil, err
	}
	if len(sealed) < g.NonceSize() {
		return nil, errors.New("damaged secret")
	}
	return g.Open(nil, sealed[:g.NonceSize()], sealed[g.NonceSize():], []byte(place))
}

func vaultID(key []byte) string {
	h := sha256.Sum256(append([]byte("homegrown vault "), key...))
	return hex.EncodeToString(h[:])
}

// Ready reports whether this server takes part and can do everything that the
// control plane does.
func (s *Server) Ready() bool {
	_, err := s.vault.get()
	return err == nil && s.Started()
}

// unlock finds the key for secrets: on the disk, or on another server. The
// leader creates it for a new garden.
func (s *Server) unlock(ctx context.Context) error {
	if _, err := s.vault.get(); err == nil {
		return nil
	}
	own, err := os.ReadFile(s.cfg.VaultFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var id string
	err = s.get(ctx, keyVault, &id)
	switch {
	case isNotFound(err) && !s.isLeader():
		return nil // wait until the leader has created it
	case isNotFound(err):
		if len(own) != vaultKeySize {
			own = make([]byte, vaultKeySize)
			_, _ = rand.Read(own) // never fails
			if err := system.WriteFile(s.cfg.VaultFile, own); err != nil {
				return err
			}
		}
		id = vaultID(own)
		r, err := s.db.Txn(ctx).If(absent(keyVault)).Then(put(keyVault, id)).Else(clientv3.OpGet(keyVault)).Commit()
		if err != nil {
			return err
		}
		if !r.Succeeded {
			return errors.New("another server created the key for secrets at the same time")
		}
	case err != nil:
		return err
	}
	if len(own) != vaultKeySize || vaultID(own) != id {
		if own, err = s.cfg.FetchKey(ctx); err != nil {
			return err
		}
		if len(own) != vaultKeySize || vaultID(own) != id {
			return errors.New("another server sent the wrong key for secrets")
		}
		if err := system.WriteFile(s.cfg.VaultFile, own); err != nil {
			return err
		}
		log.Print("control: received the key for secrets")
	}
	s.vault.mu.Lock()
	s.vault.key = own
	s.vault.mu.Unlock()
	return nil
}

// shareKey gives the key to servers that store the control plane's data.
func (s *Server) shareKey(ctx context.Context, id int, hash string) ([]byte, error) {
	st, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range st.Nodes {
		if n.ID == id && n.CertHash == hash && (n.Voter || n.Learner) {
			return s.vault.get()
		}
	}
	return nil, failure{403, "only servers of the control plane may do this"}
}
