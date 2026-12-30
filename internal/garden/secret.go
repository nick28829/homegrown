package garden

import (
	"errors"
	"time"

	"github.com/distribution/reference"
)

// SecretRef points to a value that only the servers get which need it. The
// version makes containers start again when the value changes.
type SecretRef struct {
	Name    string
	Version string `json:",omitempty"` // set by the control plane
}

// SecretKey is how servers find the value of a secret.
func SecretKey(project string, r SecretRef) string { return project + "/" + r.Name + "@" + r.Version }

// MaxSecret is the largest value in bytes.
const MaxSecret = 64 << 10

// SecretStatus describes a secret for people. Nobody can read its value back.
type SecretStatus struct {
	Name    string
	Changed time.Time
	By      string
	Apps    []string // that use it
}

// Registry is a login for private images. The password is never sent to
// people.
type Registry struct {
	Host     string
	User     string
	Password string `json:",omitempty"`
	Changed  time.Time
	By       string
}

// RegistryHost returns where an image comes from, for example ghcr.io.
func RegistryHost(image string) (string, error) {
	n, err := reference.ParseDockerRef(image)
	if err != nil {
		return "", errors.New("this is not the name of an image")
	}
	return reference.Domain(n), nil
}
