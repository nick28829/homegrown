package garden

import (
	"net/netip"
	"reflect"
	"testing"
	"time"
)

func TestWindow(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(clock, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		window, time string
		want         bool
	}{
		{"02:00-05:00", "01:59", false},
		{"02:00-05:00", "02:00", true},
		{"02:00-05:00", "04:59", true},
		{"02:00-05:00", "05:00", false},
		{"23:00-01:00", "23:30", true},
		{"23:00-01:00", "00:59", true},
		{"23:00-01:00", "01:00", false},
		{"23:00-01:00", "12:00", false},
		{"2:00-5:00", "03:00", true},
		{"always", "12:00", true},
		{"never", "12:00", false},
	} {
		w, err := ParseWindow(tc.window)
		if err != nil {
			t.Fatal(err)
		}
		if got := w.Contains(at(tc.time)); got != tc.want {
			t.Errorf("%s contains %s: %v", tc.window, tc.time, got)
		}
	}
	for _, s := range []string{"", "02:00", "25:00-26:00", "02:00-02:00", "sometimes"} {
		if _, err := ParseWindow(s); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
}

func TestToken(t *testing.T) {
	want := NewToken("abc", []string{"192.0.2.1:7443", "[2001:db8::1]:7443"}, netip.MustParsePrefix("10.90.0.0/16"))
	got, err := ParseToken(" " + want.String() + "\n")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	s := want.String()
	for _, bad := range []string{"", "hg1.", s[4:], s[:len(s)-9], "hg2." + s[4:]} {
		if _, err := ParseToken(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
