package garden

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Role is what a person or a machine token may do in a project. Each role
// includes the ones before it.
type Role string

const (
	Viewer    Role = "viewer"    // sees resources and logs, but no secrets
	Developer Role = "developer" // creates and changes resources
	Admin     Role = "admin"     // manages members and tokens, deletes the project
)

var ranks = map[Role]int{Viewer: 1, Developer: 2, Admin: 3}

// Includes reports whether the role may do what another role may do. An
// unknown role may do nothing.
func (r Role) Includes(other Role) bool { return ranks[other] > 0 && ranks[r] >= ranks[other] }

func (r Role) Check() error {
	if ranks[r] == 0 {
		return fmt.Errorf("%q is not a role. Use viewer, developer or admin", string(r))
	}
	return nil
}

// Project is the unit of permissions, and the resources in it share a network.
type Project struct {
	Name    string
	Created time.Time
	Members map[string]Role `json:",omitempty"` // by user name
}

// User is a person. Operators manage the garden and may do everything.
type User struct {
	Name     string
	Operator bool
	Created  time.Time
	Password string `json:",omitempty"` // hash, only within the control plane
	// Factor is the encrypted secret of an authenticator app, if the user has
	// one. NewFactor waits for its first code. Codes count only once, so
	// Step is the latest one that was used.
	Factor    []byte `json:",omitempty"`
	NewFactor []byte `json:",omitempty"`
	Step      int64  `json:",omitempty"`
}

// UserStatus describes a user for people.
type UserStatus struct {
	Name     string
	Operator bool
	Created  time.Time
	Invited  bool            // has not chosen a password yet
	Factor   bool            // needs a code to sign in
	Projects map[string]Role `json:",omitempty"`
}

// MachineToken lets CI and other programs work in one project.
type MachineToken struct {
	Name    string
	Project string
	Role    Role
	By      string // who created it
	Created time.Time
	Expires time.Time
	Hash    string `json:",omitempty"` // only within the control plane
}

func (t MachineToken) Check(now time.Time) error {
	if err := CheckName(t.Name); err != nil {
		return err
	}
	if err := t.Role.Check(); err != nil {
		return err
	}
	switch {
	case t.Role == Admin:
		return errors.New("a machine token can be a viewer or a developer, but not an admin")
	case !t.Expires.After(now):
		return errors.New("the token would already have expired")
	case t.Expires.After(now.Add(maxTokenLife)):
		return errors.New("a machine token can be valid for at most one year")
	}
	return nil
}

const maxTokenLife = 366 * 24 * time.Hour

// Change is an entry of the audit log.
type Change struct {
	At      time.Time
	By      string
	Action  string
	Project string `json:",omitempty"`
	Target  string `json:",omitempty"`
}

// MinPassword is the least number of characters. Longer is better than
// complicated.
const MinPassword = 12

// CheckPassword accepts passwords that cannot be guessed through the API.
func CheckPassword(name, password string) error {
	switch {
	case len([]rune(password)) < MinPassword:
		return fmt.Errorf("the password needs at least %d characters", MinPassword)
	case len(password) > 1000:
		return errors.New("the password is too long")
	case strings.Count(password, password[:1]) == len(password):
		return errors.New("the password is too simple")
	case strings.EqualFold(password, name):
		return errors.New("the password must differ from the name")
	}
	return nil
}

// Session is the answer when someone signs in.
type Session struct {
	User    string
	Secret  string
	Expires time.Time
}

type LoginRequest struct {
	Name, Password string
	Code           string `json:",omitempty"` // of the authenticator app
}

// Factor is what an authenticator app needs.
type Factor struct {
	Secret string
	URL    string // the content of the QR code
}

// AcceptRequest uses an invitation.
type AcceptRequest struct{ Secret, Password string }

// Me tells callers who they are.
type Me struct {
	Name      string
	Operator  bool
	User      bool // a person, not a machine or the administrator of a server
	Factor    bool // needs a code to sign in
	Projects  map[string]Role
	Addresses []string // where the garden can be reached now
}

// Access is what someone needs to use a garden from anywhere. The fingerprint
// protects against impostors, as in a join token.
type Access struct {
	Secret      string   `json:"s"`
	Fingerprint string   `json:"f"`
	Addresses   []string `json:"a"` // host:port, a name has a public certificate
}

// Kinds of access, which must not be mixed up.
const (
	Invitation = "hgi1."
	Machine    = "hgm1."
)

func (a Access) Encode(kind string) string {
	raw, _ := json.Marshal(a) // cannot fail for this type
	return kind + base64.RawURLEncoding.EncodeToString(raw)
}

func ParseAccess(kind, s string) (Access, error) {
	var a Access
	body, ok := strings.CutPrefix(strings.TrimSpace(s), kind)
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if !ok || err != nil || json.Unmarshal(raw, &a) != nil || a.Secret == "" || a.Fingerprint == "" || len(a.Addresses) == 0 {
		return a, errors.New("this is not valid, copy all of it")
	}
	return a, nil
}
