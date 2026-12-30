package control

import (
	"encoding/base32"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"homegrown.tech/internal/garden"
)

func TestCodes(t *testing.T) {
	secret := []byte("12345678901234567890") // the examples of RFC 6238
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 20000000000: "353130"} {
		if got := codeAt(secret, at/codeEvery); got != want {
			t.Errorf("at %d: %s, want %s", at, got, want)
		}
	}
	now := time.Unix(59, 0)
	step, ok := matchCode(secret, "287 082", 0, now)
	if !ok || step != 1 {
		t.Error("the right code is refused")
	}
	if _, ok := matchCode(secret, "287082", step, now); ok {
		t.Error("a code counts twice")
	}
	if _, ok := matchCode(secret, "287082", 0, now.Add(2*time.Minute)); ok {
		t.Error("an old code counts")
	}
}

func TestSecondFactor(t *testing.T) {
	s := testServer(t)
	fill(t, s)
	h := s.People(false)
	root := person{t, s.People(true), ""}
	invitation := func(path string) string {
		var text string
		root.must("POST", path, garden.User{}, &text)
		a, err := garden.ParseAccess(garden.Invitation, text)
		if err != nil {
			t.Fatal(err)
		}
		return a.Secret
	}
	var session garden.Session
	person{t, h, ""}.must("POST", "/api/v1/accept", garden.AcceptRequest{Secret: invitation("/api/v1/users/eve"), Password: password}, &session)
	eve := person{t, h, session.Secret}

	if code := eve.call("POST", "/api/v1/factor", "a wrong password", nil); code != 400 {
		t.Errorf("a wrong password: %d", code)
	}
	var f garden.Factor
	eve.must("POST", "/api/v1/factor", password, &f)
	secret, err := base32.StdEncoding.DecodeString(f.Secret)
	if err != nil {
		t.Fatal(err)
	}
	step := time.Now().Unix() / codeEvery
	login := func(code string) int {
		return person{t, h, ""}.call("POST", "/api/v1/login", garden.LoginRequest{Name: "eve", Password: password, Code: code}, &session)
	}
	if login("") != 200 {
		t.Error("the factor counts before its first code")
	}
	eve.must("PUT", "/api/v1/factor", codeAt(secret, step-1), nil)
	if login("") != 401 || login(codeAt(secret, step-1)) != 403 {
		t.Error("no code, or a used one, is enough")
	}
	if login(codeAt(secret, step)) != 200 || login(codeAt(secret, step)) != 403 {
		t.Error("a code must count exactly once")
	}
	if code := eve.call("DELETE", "/api/v1/factor", "000000", nil); code != 403 {
		t.Errorf("turned off with a wrong code: %d", code)
	}
	// Someone who lost the phone gets a new invitation.
	person{t, h, ""}.must("POST", "/api/v1/accept", garden.AcceptRequest{Secret: invitation("/api/v1/users/eve/invitation"), Password: password}, &session)
	if login("") != 200 {
		t.Error("an invitation does not remove the second factor")
	}
	if n, _ := s.audit(t.Context(), "", 100); strings.Contains(n[0].Action, "code") {
		t.Error("codes are in the audit log")
	}
}

// Another website can make a browser send the cookie, but must not get in.
func TestCookie(t *testing.T) {
	s := testServer(t)
	fill(t, s)
	session, signIn := newSession("ann")
	if _, err := s.db.Txn(t.Context()).Then(signIn, clientv3.OpPut(keyUsers+"ann", `{"Name":"ann"}`)).Commit(); err != nil {
		t.Fatal(err)
	}
	send := func(method, path, header string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader("null"))
		r.AddCookie(&http.Cookie{Name: webCookie, Value: session.Secret})
		if header != "" {
			r.Header.Set(webHeader, header)
		}
		w := httptest.NewRecorder()
		s.People(false).ServeHTTP(w, r)
		return w
	}
	if w := send("GET", "/api/v1/me", ""); w.Code != 401 {
		t.Errorf("without the header: %d", w.Code)
	}
	if w := send("GET", "/api/v1/me", "1"); w.Code != 200 {
		t.Errorf("with the header: %d %s", w.Code, w.Body)
	}
	w := send("POST", "/api/v1/logout", "1")
	if c := w.Result().Cookies(); w.Code != 200 || len(c) != 1 || c[0].MaxAge >= 0 {
		t.Errorf("signing out: %d %v", w.Code, c)
	}
	if v, ok := webResult(httptest.NewRequest("POST", "/api/v1/login", nil), session).(cookied); !ok || v.v.(garden.Session).Secret != "" ||
		!v.cookie.HttpOnly || !v.cookie.Secure || v.cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("%+v", v)
	}
}
