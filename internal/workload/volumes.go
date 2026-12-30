package workload

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"homegrown.tech/internal/garden"
)

const (
	trash     = "deleted-"
	keepTrash = 7 * 24 * time.Hour
)

// volumesOf returns the directories of a container's volumes.
func (m *Manager) volumesOf(r garden.Replica) map[string]string {
	all := map[string]string{}
	for name, path := range r.Spec.Volumes {
		all[path] = filepath.Join(m.Volumes, r.Volume, name)
	}
	return all
}

// KeepVolumes puts the data of deleted volumes aside and deletes it some days
// later. The list must come from the control plane, not from the disk.
func (m *Manager) KeepVolumes(all []garden.Volume) {
	if err := m.keepVolumes(all, time.Now()); err != nil {
		log.Printf("volumes: %v", err)
	}
}

func (m *Manager) keepVolumes(all []garden.Volume, now time.Time) error {
	keep := map[string]bool{}
	for _, v := range all {
		keep[v.ID] = true
	}
	m.mu.Lock()
	for _, w := range m.active {
		keep[w.c.Volume] = true
	}
	m.mu.Unlock()
	entries, err := os.ReadDir(m.Volumes)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		old := filepath.Join(m.Volumes, e.Name())
		if rest, ok := strings.CutPrefix(e.Name(), trash); ok {
			at, _, _ := strings.Cut(rest, "-")
			seconds, err := strconv.ParseInt(at, 10, 64)
			if err != nil || now.Sub(time.Unix(seconds, 0)) < keepTrash {
				continue
			}
			if err := os.RemoveAll(old); err != nil {
				return err
			}
			log.Printf("volumes: %s is deleted", e.Name())
			continue
		}
		if keep[e.Name()] {
			continue
		}
		next := fmt.Sprintf("%s%d-%s", trash, now.Unix(), e.Name())
		if err := os.Rename(old, filepath.Join(m.Volumes, next)); err != nil {
			return err
		}
		log.Printf("volumes: %s was removed from the garden. Its data stays in %s for 7 days", e.Name(), filepath.Join(m.Volumes, next))
	}
	return nil
}
