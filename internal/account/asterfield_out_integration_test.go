// SPDX-License-Identifier: Apache-2.0
//go:build integration

package account_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/asterfield-dev/maply/internal/account"
	"github.com/asterfield-dev/maply/internal/oidc/oidctest"
)

var out = map[string]any{account.EventSignOut: map[string]any{}}

// One browser signed out there is one browser out here, whoever did it: the
// person in that browser itself ("own") or from another one.
func TestASignOutOfOneBrowser(t *testing.T) {
	for name, body := range map[string]map[string]any{"from the list": {}, "in that browser": {"own": true}} {
		t.Run(name, func(t *testing.T) {
			s := setup(t)
			s.on()
			phone, laptop := astAnya, astAnya
			phone.SID, laptop.SID = "sid-phone", "sid-laptop"
			a, b := s.in(phone), s.in(laptop)
			token := func(jti, sid string) string {
				return s.asterfield.EventToken("ast-anya", jti, map[string]any{account.EventSignOut: body}, func(c map[string]any) {
					if sid != "" {
						c["sid"] = sid
					}
				})
			}
			if status := s.event(token("o-phone", "sid-phone")); status != http.StatusNoContent || a.me() != nil || b.me() == nil {
				t.Fatalf("= %d, the phone %v, the laptop %v", status, a.me(), b.me())
			}
			if status := s.event(token("o-tablet", "sid-tablet")); status != http.StatusNoContent || b.me() == nil {
				t.Fatalf("a browser maply never saw = %d", status)
			}
			s.asterfield.SignInAs(phone)
			if code := a.open(startURL("asterfield")); code != "expired" || a.me() != nil {
				t.Fatalf("a sign-in from before the sign-out = %q", code)
			}
			// It says nothing of maply being disconnected.
			if n := s.countOf(`SELECT count(*) FROM maply.asterfield_link`); n != 1 {
				t.Fatalf("%d subs are left", n)
			}
			if status := s.event(token("o-all", "")); status != http.StatusNoContent || b.me() != nil {
				t.Fatalf("without a sid = %d", status)
			}
		})
	}
}

// The sign-out comes while a sign-in is on its way: the code is traded and
// the session is not written yet, or the ID token is from before it.
func TestASignInOvertakenByASignOut(t *testing.T) {
	s := setup(t)
	s.on()
	s.asterfield.SignInAs(astAnya)
	b := s.browser()
	back := b.begin("asterfield")
	s.asterfield.Edit(func(map[string]any) {
		// The token is being made: everything after this is later.
		go s.event(s.asterfield.EventToken("ast-anya", "o-race", out, nil))
	})
	code := b.open(back.String())
	s.asterfield.Edit(nil)
	for i := 0; s.countOf(`SELECT count(*) FROM maply.asterfield_event`) == 0; i++ {
		if time.Sleep(20 * time.Millisecond); i > 200 {
			t.Fatal("the event did not come")
		}
	}
	if code != "ok" && code != "expired" || b.me() != nil || s.countOf(`SELECT count(*) FROM maply.session`) != 0 {
		t.Fatalf("the sign-in = %q, and the browser is %v", code, b.me())
	}
	if code := b.open(startURL("asterfield")); code != "expired" {
		t.Fatalf("in the second of the sign-out = %q", code)
	}
	// Begun once more it is later.
	s.tick()
	if code := b.open(startURL("asterfield")); code != "ok" || b.me() == nil {
		t.Fatalf("the next sign-in = %q", code)
	}
}

// A sign-out here is one of the Asterfield account in this browser too.
func TestTheSignOutGoesOnToAsterfield(t *testing.T) {
	s := setup(t)
	s.telegram.SignInAs(anya)
	native := s.browser()
	native.open(startURL("telegram"))
	s.on()
	// A browser that never came through it has nothing there to end.
	if status, got := native.send("POST", "/auth/logout", "{}"); status != http.StatusOK || got["to"] != nil || got["open"] != nil {
		t.Fatalf("a browser from before = %d %v", status, got)
	}

	for _, path := range []string{"/auth/logout", "/auth/logout/all"} {
		b := s.in(astAnya)
		status, got := b.send("POST", path, "{}")
		to, _ := got["to"].(string)
		if status != http.StatusOK || !strings.HasPrefix(to, s.asterfield.Issuer+"/end_session?") || got["open"] != nil || b.me() != nil {
			t.Fatalf("%s = %d %v", path, status, got)
		}
		b.open(to)
		q := s.asterfield.LastSignOut()
		if q.Get("post_logout_redirect_uri") != s.srv.URL || strings.Count(q.Get("id_token_hint"), ".") != 2 {
			t.Fatalf("%s: the account is asked with %v", path, q)
		}
		// Once more there is nothing to show it.
		if _, got := b.send("POST", "/auth/logout", "{}"); got["to"] != nil || got["open"] != nil {
			t.Fatalf("%s, and again = %v", path, got)
		}
		s.tick()
	}

	// The account is away: out of maply all the same, and it is said that the
	// account is open. So it is for a token no cookie takes.
	page := s.asterfield.Issuer + "/account"
	b := s.in(astAnya)
	s.asterfield.Down(true)
	if status, got := b.send("POST", "/auth/logout", "{}"); status != http.StatusOK || got["open"] != page || got["to"] != nil || b.me() != nil {
		t.Fatalf("with the account away = %d %v", status, got)
	}
	s.asterfield.Down(false)
	long := astAnya
	long.Name = strings.Repeat("я", 2000)
	b = s.in(long)
	if status, got := b.send("POST", "/auth/logout", "{}"); status != http.StatusOK || got["open"] != page || got["to"] != nil || b.me() != nil {
		t.Fatalf("with a long token = %d %v", status, got)
	}
	// Whatever became of it there, the next sign-in asks who it is.
	b.open(startURL("asterfield"))
	if q := s.asterfield.LastAuthRequest(); q.Get("prompt") != "login" {
		t.Fatalf("the request after a sign-out = %v", q)
	}
	if logs := s.logs.String(); strings.Contains(logs, "eyJ") {
		t.Fatalf("the log carries a token:\n%s", logs)
	}
}

// A begun sign-in is good for one return, and made-up codes are not for the
// provider to sort out.
func TestABegunSignInComesBackOnce(t *testing.T) {
	s := setup(t)
	s.on()
	s.asterfield.SignInAs(astAnya)
	from := func(ip string) []string { return []string{"CF-Connecting-IP", ip} }
	get := func(b *browser, to, ip string) string {
		t.Helper()
		req, _ := http.NewRequest("GET", to, nil)
		if h := from(ip); ip != "" {
			req.Header.Set(h[0], h[1])
		}
		b.stop()
		defer func() { b.c.CheckRedirect = nil }()
		resp, err := b.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		u, _ := url.Parse(resp.Header.Get("Location"))
		return u.Query().Get("auth")
	}

	// Somebody keeps the cookie of one sign-in and brings it from everywhere.
	b := s.browser()
	back := b.begin("asterfield")
	kept := b.cookie(account.FlowCookie)
	for i := range 60 {
		c := s.browser()
		c.setCookie(account.FlowCookie, kept)
		want := "expired"
		if i == 0 {
			want = "failed"
		}
		if code := get(c, with(back, "code", fmt.Sprintf("junk-%d", i)), fmt.Sprintf("198.51.100.%d", i+1)); code != want {
			t.Fatalf("return %d = %q, want %q", i, code, want)
		}
	}
	if n := s.asterfield.TokenRequests(); n != 1 {
		t.Fatalf("one sign-in asked the account %d times", n)
	}
	if code := get(b, back.String(), "198.51.100.200"); code != "expired" {
		t.Fatalf("the sign-in itself, after that = %q", code)
	}

	// One sign-in for each code, all from one network: it is stopped, and
	// nobody else is.
	refused := 0
	for range 9 {
		c := s.browser()
		if get(c, with(c.begin("asterfield"), "code", "junk"), "203.0.113.7") == "rate_limited" {
			refused++
		}
	}
	if n := s.asterfield.TokenRequests(); refused != 4 || n != 6 {
		t.Fatalf("%d of nine are refused, and the account was asked %d times", refused, n)
	}
	s.move(time.Minute)
	if code := s.browser().open(startURL("asterfield")); code != "ok" {
		t.Fatalf("somebody honest = %q", code)
	}
}

// Made-up codes from many networks, each within its own limit, close the
// sign-in to nobody, with Asterfield or without.
func TestAFloodOfCodesClosesTheSignInToNobody(t *testing.T) {
	for _, way := range []string{"asterfield", "google"} {
		t.Run(way, func(t *testing.T) {
			s := setup(t)
			if way == "asterfield" {
				s.on()
				s.asterfield.SignInAs(astAnya)
			} else {
				s.google.SignInAs(oidctest.Identity{Sub: "g-gleb"})
			}
			honest := func(i int) {
				t.Helper()
				if code := s.browser().at(fmt.Sprintf("192.0.2.%d", i+1)).open(startURL(way)); code != "ok" {
					t.Fatalf("somebody honest after %d networks = %q", i, code)
				}
			}
			for i := range 64 {
				for range 5 {
					c := s.browser().at(fmt.Sprintf("2001:db8:0:%x::1", i))
					if code := c.open(with(c.begin(way), "code", "junk")); code != "failed" {
						t.Fatalf("a made-up code of network %d = %q", i, code)
					}
				}
				if i%8 == 0 {
					honest(i)
				}
			}
			honest(64)
		})
	}
}

// While the account is slow only so many wait on it, and the next ones wait
// here for a moment instead of being refused.
func TestOnlySoManyCodesAreTradedAtOnce(t *testing.T) {
	s := setup(t)
	s.on()
	s.asterfield.SignInAs(astAnya)
	const people, most = 40, 32
	release := s.asterfield.Hold()
	defer release()
	codes := make(chan string, people)
	var begun []func()
	for i := range people {
		b := s.browser().at(fmt.Sprintf("192.0.2.%d", i+1))
		back := b.begin("asterfield").String()
		begun = append(begun, func() { codes <- b.open(back) })
	}
	for _, f := range begun {
		go f()
	}
	for end := time.Now().Add(2 * time.Second); s.asterfield.Held() < most && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if n := s.asterfield.Held(); n != most {
		t.Errorf("%d codes are at the account at once, want %d", n, most)
	}
	release()
	for range people {
		if code := <-codes; code != "ok" {
			t.Errorf("one of them = %q", code)
		}
	}
}

// Somebody's loop of made-up events does not hold up a sign-out: only what
// is not the account's counts, and the account's own has no limit.
func TestALoopOfEventsHoldsUpNobody(t *testing.T) {
	s := setup(t)
	s.on()
	b := s.in(astAnya)
	post := func(ip, token string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", s.srv.URL+"/auth/asterfield/events", strings.NewReader(url.Values{"logout_token": {token}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("CF-Connecting-IP", ip)
		resp, err := s.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	bad := s.asterfield.EventTokenAs("logout+jwt", oidctest.OtherKey(), "ast-anya", "l-bad", out)
	got := map[int]int{}
	for range 70 {
		got[post("198.51.100.9", bad)]++
	}
	if got[http.StatusBadRequest] != 60 || got[http.StatusTooManyRequests] != 10 {
		t.Fatalf("the loop = %v", got)
	}
	// One of the account is heard from there too: whoever sends the others can
	// be in the same network.
	if status := post("198.51.100.9", s.asterfield.EventToken("ast-nobody", "l-same", out, nil)); status != http.StatusNoContent {
		t.Fatalf("an event of the account after the loop = %d", status)
	}
	// The account has more to tell in this minute than any limit had room for.
	for i := range 320 {
		if status := post("192.0.2.1", s.asterfield.EventToken("ast-nobody", fmt.Sprintf("l-%d", i), out, nil)); status != http.StatusNoContent {
			t.Fatalf("event %d of the account = %d", i, status)
		}
	}
	if status := post("192.0.2.1", s.asterfield.EventToken("ast-anya", "l-out", out, nil)); status != http.StatusNoContent || b.me() != nil {
		t.Fatalf("the sign-out = %d", status)
	}
}

// Who is signed in to Asterfield is signed in here without a button, and the
// guest of the browser goes into the new account. "Sign out on every device"
// holds in the browsers that Asterfield would let in again, and in one that was
// not in maply.
func TestSignedInByItself(t *testing.T) {
	s := setup(t)
	s.on()
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO maply.site_player (id) VALUES ('11111111-1111-4111-8111-111111111111')`); err != nil {
		t.Fatal(err)
	}
	s.asterfield.SetPeople([]oidctest.Identity{astAnya})
	elsewhere := s.asterfield.Issuer + "/account?in=0"
	laptop, phone, desk := s.browser(), s.browser(), s.browser()
	desk.open(elsewhere)
	laptop.setCookie(account.GuestCookie, "11111111-1111-4111-8111-111111111111")
	for _, b := range []*browser{laptop, phone} {
		b.open(elsewhere)
		if code := b.open(silentURL); code != "ok" || b.me() == nil {
			t.Fatalf("a silent sign-in = %q\n%s", code, s.logs)
		}
	}
	if laptop.cookie(account.GuestCookie) != "" || s.countOf(`SELECT count(*) FROM maply.site_player WHERE account_id IS NOT NULL`) != 1 {
		t.Fatal("the guest did not go into the new account")
	}

	if status, _ := phone.send("POST", "/auth/logout/all", "{}"); status != http.StatusOK {
		t.Fatalf("sign out everywhere = %d", status)
	}
	if s.countOf(`SELECT count(*) FROM maply.account WHERE signed_out_at IS NOT NULL`) != 1 || laptop.me() != nil {
		t.Fatal("not everybody is out")
	}
	for name, b := range map[string]*browser{"laptop": laptop, "desk": desk} {
		if code := b.open(silentURL); code != "" || b.me() != nil || b.cookie(account.OutCookie) == "" {
			t.Fatalf("the %s is in by itself: %q", name, code)
		}
	}
	// The button goes on working, and so does a browser that signed in to
	// Asterfield since.
	if code := laptop.open(startURL("asterfield")); code != "" {
		t.Fatalf("the button = %q, want the page that asks who it is", code)
	}
	s.there.Store(time.Now().Add(time.Minute).Unix())
	tablet := s.browser()
	tablet.open(elsewhere)
	if code := tablet.open(silentURL); code != "ok" || tablet.me() == nil {
		t.Fatalf("a new sign-in there = %q\n%s", code, s.logs)
	}
}

// A deleted account stays deleted: no other browser of the person makes a new
// one by itself, also one that was put out before and has not been opened
// since. The button makes one.
func TestADeletedAccountComesBackWithTheButtonAlone(t *testing.T) {
	s := setup(t)
	s.on()
	s.asterfield.SetPeople([]oidctest.Identity{astAnya})
	elsewhere := s.asterfield.Issuer + "/account?in=0"
	laptop, tablet, phone := s.browser(), s.browser(), s.browser()
	for _, b := range []*browser{laptop, tablet, phone} {
		b.open(elsewhere)
	}
	enter := func(b *browser, to string) {
		t.Helper()
		if code := b.open(to); code != "ok" || b.me() == nil {
			t.Fatalf("a sign-in = %q\n%s", code, s.logs)
		}
	}
	enter(laptop, silentURL)
	enter(phone, silentURL)
	if status, _ := phone.send("POST", "/auth/logout/all", "{}"); status != http.StatusOK {
		t.Fatalf("sign out everywhere = %d", status)
	}
	s.asterfield.SignInAs(astAnya)
	s.there.Store(time.Now().Add(time.Minute).Unix())
	enter(phone, startURL("asterfield"))
	tablet.open(elsewhere)
	enter(tablet, silentURL)
	if status, out := phone.send("DELETE", "/api/account", `{"confirm":"delete"}`); status != http.StatusOK {
		t.Fatalf("delete = %d %v", status, out)
	}
	for name, b := range map[string]*browser{"laptop": laptop, "tablet": tablet, "phone": phone} {
		if code := b.open(silentURL); code != "" || b.me() != nil {
			t.Fatalf("the %s is back in by itself: %q", name, code)
		}
	}
	if s.countOf(`SELECT count(*) FROM maply.account`) != 0 || s.countOf(`SELECT count(*) FROM maply.session_put_out`) != 4 {
		t.Fatal("the account is back, or a browser was forgotten")
	}
	s.asterfield.SignInAs(astAnya)
	enter(laptop, startURL("asterfield"))
}
