package garden

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

const tokenPrefix = "hg1."

// Token lets one server join. It carries the fingerprint of the garden's
// certificate, so that the server cannot be tricked into joining another one.
type Token struct {
	Secret      string   `json:"s"`
	Fingerprint string   `json:"f"`
	Addresses   []string `json:"a"` // where to reach the garden, host:port
}

func NewToken(fingerprint string, addresses []string) Token {
	return Token{rand.Text(), fingerprint, addresses}
}

func (t Token) String() string {
	raw, _ := json.Marshal(t) // cannot fail for this type
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
}

func ParseToken(s string) (Token, error) {
	var t Token
	body, ok := strings.CutPrefix(strings.TrimSpace(s), tokenPrefix)
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if !ok || err != nil || json.Unmarshal(raw, &t) != nil || t.Secret == "" || t.Fingerprint == "" || len(t.Addresses) == 0 {
		return t, errors.New("this is not a valid join token, copy all of it")
	}
	return t, nil
}

// HashSecret is what the garden stores instead of the secret itself.
func HashSecret(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}
