package garden

import (
	"fmt"
	"strings"
	"time"
)

// Window is a time of day in UTC, or "always" or "never".
type Window struct{ text string }

const clock = "15:04"

func ParseWindow(s string) (Window, error) {
	if s == "always" || s == "never" {
		return Window{s}, nil
	}
	from, to, ok := strings.Cut(s, "-")
	a, err1 := time.Parse(clock, from)
	b, err2 := time.Parse(clock, to)
	if !ok || err1 != nil || err2 != nil || a.Equal(b) {
		return Window{}, fmt.Errorf("%q is not a time like 02:00-05:00, always or never", s)
	}
	return Window{a.Format(clock) + "-" + b.Format(clock)}, nil
}

func (w Window) String() string { return w.text }

// Contains reports whether t is inside. A window may span midnight.
func (w Window) Contains(t time.Time) bool {
	switch w.text {
	case "always":
		return true
	case "never", "":
		return false
	}
	from, to, _ := strings.Cut(w.text, "-")
	now := t.UTC().Format(clock)
	if from < to {
		return from <= now && now < to
	}
	return from <= now || now < to
}

func (w Window) MarshalText() ([]byte, error) { return []byte(w.text), nil }

func (w *Window) UnmarshalText(b []byte) (err error) {
	*w, err = ParseWindow(string(b))
	return err
}
