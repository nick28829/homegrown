package garden

import "testing"

func TestRoles(t *testing.T) {
	for _, tc := range []struct {
		have, need Role
		want       bool
	}{
		{Viewer, Viewer, true}, {Viewer, Developer, false}, {Developer, Viewer, true}, {Admin, Developer, true},
		{"", Viewer, false}, {"", "", false}, {Admin, "", false}, {Admin, "owner", false}, {"owner", Viewer, false},
	} {
		if got := tc.have.Includes(tc.need); got != tc.want {
			t.Errorf("%q includes %q: %v", tc.have, tc.need, got)
		}
	}
}

func TestAccess(t *testing.T) {
	a := Access{Secret: "s", Fingerprint: "f", Addresses: []string{"1.2.3.4:7443"}}
	b, err := ParseAccess(Invitation, a.Encode(Invitation))
	if err != nil || b.Secret != "s" || len(b.Addresses) != 1 {
		t.Errorf("%+v %v", b, err)
	}
	if _, err := ParseAccess(Machine, a.Encode(Invitation)); err == nil {
		t.Error("an invitation was taken for a machine token")
	}
}

func TestCheckPassword(t *testing.T) {
	for p, ok := range map[string]bool{"correct horse battery": true, "short": false, "": false, "aaaaaaaaaaaaaaaa": false, "annaannaanna": false} {
		if err := CheckPassword("annaannaanna", p); (err == nil) != ok {
			t.Errorf("%q: %v", p, err)
		}
	}
}
