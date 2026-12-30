package garden

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Slots of a server's subnet that containers get. Address .1 is the server.
const (
	FirstSlot = 10
	LastSlot  = 250
)

// Spec says how to run one container of an app. A change starts new containers.
type Spec struct {
	Image   string   // as the user wrote it
	Pinned  string   // the same image by its content, so that all replicas are equal
	Archs   []string // that the image exists for
	Command []string `json:",omitempty"` // instead of the image's own
	Env     map[string]string
	// Secrets become variables as well. The keys are their names.
	Secrets map[string]SecretRef `json:",omitempty"`
	Port    int                  `json:",omitempty"` // that the app listens on
	Health  string               `json:",omitempty"` // path that must answer with a 2xx or 3xx status
	// MemoryMB is reserved for each container, which cannot use more.
	MemoryMB int
	// CPU limits a container, in thousandths of a core. 0 means no limit.
	CPU int `json:",omitempty"`
}

// Version identifies the content of a spec.
func (s Spec) Version() string {
	raw, _ := json.Marshal(s) // cannot fail, and sorts Env
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:6])
}

// App is what should run.
type App struct {
	Project  string
	Name     string
	Replicas int
	Domains  []string `json:",omitempty"` // under which the internet reaches the app
	Spec     Spec
	Changed  time.Time
}

func (a App) Key() string { return a.Project + "/" + a.Name }

const maxReplicas = 50

var (
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	urlPath  = regexp.MustCompile(`^/[!-~]*$`)
	errImage = errors.New("an image is needed")
)

// Check reports what is wrong with an app that a user wants to run.
func (a App) Check() error {
	if err := CheckName(a.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if err := CheckName(a.Name); err != nil {
		return err
	}
	s := a.Spec
	switch {
	case s.Image == "":
		return errImage
	case a.Replicas < 0 || a.Replicas > maxReplicas:
		return fmt.Errorf("an app can have 0 to %d replicas", maxReplicas)
	case s.MemoryMB < 8:
		return errors.New("a container needs at least 8 MB of memory")
	case s.CPU < 0:
		return errors.New("the CPU limit cannot be negative")
	case s.Port < 0 || s.Port > 65535:
		return fmt.Errorf("%d is not a port", s.Port)
	case s.Health != "" && s.Port == 0:
		return errors.New("a health check needs a port")
	case s.Health != "" && !urlPath.MatchString(s.Health):
		return errors.New("the health check must be a path like /health")
	}
	if len(a.Domains) > 0 && s.Port == 0 {
		return errors.New("an app with a domain needs a port")
	}
	if len(a.Domains) > maxDomains {
		return fmt.Errorf("an app can have at most %d domains", maxDomains)
	}
	for i, d := range a.Domains {
		if err := CheckDomain(d); err != nil {
			return err
		}
		if slices.Contains(a.Domains[:i], d) {
			return fmt.Errorf("the domain %s is there twice", d)
		}
	}
	for k, v := range s.Env {
		if !envName.MatchString(k) {
			return fmt.Errorf("%q is not a valid name for a variable", k)
		}
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("the variable %s contains a null byte", k)
		}
	}
	for k, r := range s.Secrets {
		if !envName.MatchString(k) {
			return fmt.Errorf("%q is not a valid name for a variable", k)
		}
		if _, ok := s.Env[k]; ok {
			return fmt.Errorf("the variable %s is there twice", k)
		}
		if err := CheckName(r.Name); err != nil {
			return fmt.Errorf("secret: %w", err)
		}
	}
	return nil
}

// Replica is one container of an app on one server.
type Replica struct {
	ID      string
	Project string
	App     string
	Node    int
	Slot    int
	Version string
	Spec    Spec
	Created time.Time
}

func (r Replica) AppKey() string { return r.Project + "/" + r.App }

// Address is the private address of the container.
func (r Replica) Address(garden netip.Prefix) netip.Addr {
	b := garden.Addr().As4()
	b[2], b[3] = byte(r.Node), byte(r.Slot)
	return netip.AddrFrom4(b)
}

// ReplicaState is what a server says about a container.
type ReplicaState struct {
	ID       string
	Slot     int // in use until the container is gone
	Ready    bool
	Worked   bool   // it was ready at some time
	Restarts int    `json:",omitempty"`
	Message  string `json:",omitempty"` // what it waits for or why it does not run
}

// AppState is what the control plane remembers about an app's updates.
type AppState struct {
	Working *Spec  `json:",omitempty"` // last one that all replicas ran with
	Failed  string `json:",omitempty"` // version that did not work
	Message string `json:",omitempty"`
}

// Endpoint tells the servers where a container is.
type Endpoint struct {
	Project string
	App     string
	Address netip.Addr
	Port    int `json:",omitempty"`
	Ready   bool
}

// AppStatus describes an app for people.
type AppStatus struct {
	App
	State    AppState
	Routes   []DomainStatus  `json:",omitempty"` // state of its domains
	Replicas []ReplicaStatus `json:"Containers"`
}

type ReplicaStatus struct {
	ID       string
	Node     string
	Address  netip.Addr
	Current  bool // runs the wanted version
	Ready    bool
	Restarts int
	Message  string
}
