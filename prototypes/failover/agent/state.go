package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// LSN is a Postgres WAL position.
type LSN uint64

func (l LSN) String() string { return fmt.Sprintf("%X/%X", uint32(l>>32), uint32(l)) }

func ParseLSN(s string) (LSN, error) {
	var hi, lo uint32
	if _, err := fmt.Sscanf(s, "%X/%X", &hi, &lo); err != nil {
		return 0, fmt.Errorf("bad LSN %q: %w", s, err)
	}
	return LSN(hi)<<32 | LSN(lo), nil
}

// Position orders the logs of two members. Epoch comes first: a longer log
// from an older leader never beats a shorter log from a newer one.
// Epoch 0 means "cannot vouch for its data", so the member has no vote.
type Position struct {
	Epoch int64 `json:"epoch"`
	LSN   LSN   `json:"lsn"`
}

func (p Position) AtLeast(o Position) bool {
	return p.Epoch > o.Epoch || p.Epoch == o.Epoch && p.LSN >= o.LSN
}

// State is what a member must remember across crashes. It is fsynced before
// any action that depends on it.
type State struct {
	// Promised is the highest epoch this member voted in. It never again
	// receives WAL from a leader with a lower epoch.
	Promised int64
	// Base is the epoch of the local WAL, ignoring anything from Follow.
	Base int64
	// Follow is the leader epoch being replicated, whose own WAL starts at
	// FollowSwitch.
	Follow       int64
	FollowSwitch LSN
	// Cap is set just before promotion. If we crash before the promotion is
	// recorded, WAL past Cap is junk that nobody else has.
	Cap LSN
	// Dirty means the data directory is being replaced and is unusable.
	Dirty bool
}

// Position says how current the local data is, given the replayed LSN.
func (s State) Position(lsn LSN) Position {
	if s.Dirty {
		return Position{}
	}
	if s.Follow != 0 && lsn >= s.FollowSwitch {
		return Position{s.Follow, lsn}
	}
	if s.Cap != 0 && lsn > s.Cap {
		lsn = s.Cap
	}
	return Position{s.Base, lsn}
}

func LoadState(path string) (State, error) {
	var s State
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func (s State) Save(path string) error {
	b, _ := json.Marshal(s)
	f, err := os.Create(path + ".tmp")
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Epoch records one promotion.
type Epoch struct {
	Parent   int64 `json:"parent"`
	Timeline int   `json:"timeline"`
	// Fork is the last position shared with Parent.
	Fork LSN `json:"fork"`
	// Switch is where this epoch's own WAL begins.
	Switch LSN `json:"switch"`
}

// IsPrefix reports whether data at pos is contained in the leader's log, so
// that the member can simply stream the rest. If not, it needs a rewind.
func IsPrefix(pos Position, leader int64, history map[int64]Epoch) bool {
	if pos.Epoch == 0 {
		return false
	}
	for e := leader; e != 0; {
		if e == pos.Epoch {
			return true
		}
		h, ok := history[e]
		if !ok {
			return false
		}
		if h.Parent == pos.Epoch {
			return pos.LSN <= h.Fork
		}
		e = h.Parent
	}
	return false
}
