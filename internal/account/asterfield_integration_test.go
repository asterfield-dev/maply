// SPDX-License-Identifier: Apache-2.0
//go:build integration

package account_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/asterfield-dev/maply/internal/account"
	"github.com/asterfield-dev/maply/internal/oidc/oidctest"
)

// astAnya is Anya of the Asterfield account: her Telegram and a Google.
var astAnya = oidctest.Identity{Sub: "ast-anya", ID: 4242, Name: "Anya Petrova", Username: "anya", Googles: []string{"g-anya"}}

// on is a deploy with ASTERFIELD_ISSUER set, and off one with it taken away.
func (s *stand) on() {
	s.t.Helper()
	if s.asterfield == nil {
		s.asterfield = oidctest.Start(s.t, "maply", "ast-secret-DO-NOT-LOG", false)
		s.asterfield.Asterfield = true
		// Its clock is its own, in whole seconds as its tokens have it, and
		// stands still: what happens in one test happens in one second.
		s.there.Store(time.Now().Add(-30 * time.Second).Unix())
		s.asterfield.Now = func() time.Time { return time.Unix(s.there.Load(), 0) }
	}
	cfg := s.cfg
	cfg.AsterfieldIssuer = s.asterfield.Issuer
	cfg.Asterfield = account.Asterfield(s.asterfield.Issuer, s.srv.URL, "maply", "ast-secret-DO-NOT-LOG")
	s.restart(cfg)
}

func (s *stand) off() { s.restart(s.cfg) }

// tick is the next second at the Asterfield account.
func (s *stand) tick() { s.there.Add(1) }

// event posts a token to the events' address, as the Asterfield account does.
func (s *stand) event(token string) int {
	s.t.Helper()
	resp, err := s.srv.Client().PostForm(s.srv.URL+"/auth/asterfield/events", url.Values{"logout_token": {token}})
	if err != nil {
		s.t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func (s *stand) tell(sub, jti, name string, body map[string]any) int {
	s.t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return s.event(s.asterfield.EventToken(sub, jti, map[string]any{name: body}, nil))
}

func (b *browser) stop() {
	b.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
}

// hop opens one address and says where it sends the browser.
func (b *browser) hop(to string) *url.URL {
	b.s.t.Helper()
	if strings.HasPrefix(to, "/") {
		to = b.s.srv.URL + to
	}
	resp, err := b.c.Get(to)
	if err != nil {
		b.s.t.Fatal(err)
	}
	resp.Body.Close()
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		b.s.t.Fatal(err)
	}
	return u
}

// begin starts a sign-in and stops at the redirect back to maply.
func (b *browser) begin(provider string) *url.URL {
	b.s.t.Helper()
	b.stop()
	defer func() { b.c.CheckRedirect = nil }()
	return b.hop(b.hop(startURL(provider)).String())
}

func with(u *url.URL, k, v string) string {
	c := *u
	q := c.Query()
	if v == "" {
		q.Del(k)
	} else {
		q.Set(k, v)
	}
	c.RawQuery = q.Encode()
	return c.String()
}

func TestSignInThroughAsterfield(t *testing.T) {
	s := setup(t)
	s.on()
	s.asterfield.SignInAs(astAnya)
	b := s.browser()
	if code := b.open(startURL("asterfield")); code != "ok" {
		t.Fatalf("sign-in = %q\n%s", code, s.logs)
	}
	acc := b.me()
	tgv, _ := acc["telegram"].(map[string]any)
	if tgv["name"] != "Anya Petrova" || tgv["username"] != "anya" || acc["google"] != true || acc["via"] != "asterfield" {
		t.Fatalf("me = %v", acc)
	}
	if seen := b.seen(); seen["telegram"] != float64(4242) {
		t.Fatalf("the viewer = %v: the game of the bot is not theirs", seen)
	}
	if q := s.asterfield.LastAuthRequest(); q.Get("scope") != "openid telegram google" || q.Get("nonce") == "" || q.Get("state") == "" ||
		q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != s.srv.URL+"/auth/asterfield/callback" || q.Has("prompt") {
		t.Fatalf("the request = %v", q)
	}
	_, me := b.send("GET", "/api/me", "")
	if me["asterfield"] != s.asterfield.Issuer+"/account" {
		t.Fatalf("me names the page %v", me["asterfield"])
	}
	if n := s.countOf(`SELECT count(*) FROM core.maply_presence WHERE telegram_user_id = 4242`); n != 0 {
		t.Fatal("a sign-in wrote presence: the person would get the morning post")
	}
	first := b.cookie(account.SessionCookie)

	// After a sign-out the account is told to ask who it is, once.
	if status, _ := b.send("POST", "/auth/logout", "{}"); status != http.StatusOK || b.me() != nil {
		t.Fatalf("sign out = %d", status)
	}
	b.open(startURL("asterfield"))
	if q := s.asterfield.LastAuthRequest(); q.Get("prompt") != "login" {
		t.Fatalf("the request after a sign-out = %v", q)
	}
	b.open(startURL("asterfield"))
	if q := s.asterfield.LastAuthRequest(); q.Has("prompt") {
		t.Fatalf("the request after that = %v", q)
	}

	// Somebody without a Telegram has an account too.
	s.asterfield.SignInAs(oidctest.Identity{Sub: "ast-gleb", Googles: []string{"g-gleb"}})
	g := s.browser()
	if code := g.open(startURL("asterfield")); code != "ok" {
		t.Fatalf("without a Telegram = %q", code)
	}
	if acc := g.me(); acc["telegram"] != nil || acc["google"] != true {
		t.Fatalf("me without a Telegram = %v", acc)
	}
	if seen := g.seen(); seen["telegram"] != float64(0) || seen["account"] == "" {
		t.Fatalf("the viewer without a Telegram = %v", seen)
	}

	logs := s.logs.String()
	for _, secret := range []string{"4242", "g-anya", "ast-anya", "ast-gleb", "Anya", "127.0.0.1", "DO-NOT-LOG", first} {
		if strings.Contains(logs, secret) {
			t.Fatalf("the log carries %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs, "provider=asterfield intent=login result=ok") {
		t.Fatalf("the log has no result:\n%s", logs)
	}
}

// Everybody who has an account comes back to it, whatever they signed in with
// before, and nobody is signed out by the change.
func TestNobodyLosesTheirAccount(t *testing.T) {
	s := setup(t)
	s.telegram.SignInAs(anya)
	tgBrowser := s.browser()
	tgBrowser.open(startURL("telegram"))
	anyas := tgBrowser.seen()["account"]
	s.google.SignInAs(oidctest.Identity{Sub: "g-gleb"})
	googleBrowser := s.browser()
	googleBrowser.open(startURL("google"))
	glebs := googleBrowser.seen()["account"]
	_, before := tgBrowser.send("GET", "/api/me", "")
	if _, there := before["asterfield"]; there {
		t.Fatalf("me without the setting = %v", before)
	}

	s.on()
	if tgBrowser.me()["via"] != "telegram" || googleBrowser.me()["via"] != "google" {
		t.Fatal("a session from before is over")
	}
	s.asterfield.SignInAs(oidctest.Identity{Sub: "ast-anya", ID: 4242, Name: "Anya Petrova", Username: "anya"})
	b := s.browser()
	b.open(startURL("asterfield"))
	if seen := b.seen(); seen["account"] != anyas {
		t.Fatalf("found by Telegram = %v, want %v", seen, anyas)
	}
	s.asterfield.SignInAs(oidctest.Identity{Sub: "ast-gleb", Googles: []string{"g-gleb"}})
	c := s.browser()
	c.open(startURL("asterfield"))
	if seen := c.seen(); seen["account"] != glebs {
		t.Fatalf("found by Google = %v, want %v", seen, glebs)
	}
	// The sub alone is enough from now on.
	s.asterfield.SignInAs(oidctest.Identity{Sub: "ast-gleb", Googles: []string{"g-another"}})
	d := s.browser()
	d.open(startURL("asterfield"))
	if seen := d.seen(); seen["account"] != glebs {
		t.Fatalf("found by the sub = %v, want %v", seen, glebs)
	}

	// Taking the setting away brings the old ways in back, to the same
	// accounts, and ends nobody's session.
	s.off()
	for name, x := range map[string]*browser{"Telegram": tgBrowser, "Asterfield": b} {
		if x.seen()["account"] != anyas {
			t.Fatalf("the session of %s is over after the way back", name)
		}
	}
	again := s.browser()
	if code := again.open(startURL("telegram")); code != "ok" || again.seen()["account"] != anyas {
		t.Fatalf("Telegram after the way back = %q, %v", code, again.seen())
	}
	if code := again.open(startURL("asterfield")); code != "unavailable" {
		t.Fatalf("Asterfield after the way back = %q", code)
	}
	if q := s.telegram.LastAuthRequest(); q.Has("prompt") {
		t.Fatalf("Telegram's request = %v", q)
	}
}

// The two sign-ins of one Asterfield account were two accounts here.
func TestTwoAccountsOfOnePersonAreJoinedAtTheSignIn(t *testing.T) {
	s := setup(t)
	s.telegram.SignInAs(anya)
	a := s.browser()
	a.open(startURL("telegram"))
	s.google.SignInAs(oidctest.Identity{Sub: "g-anya"})
	g := s.browser()
	g.open(startURL("google"))
	if a.seen()["account"] == g.seen()["account"] {
		t.Fatal("one account already")
	}
	s.on()
	s.asterfield.SignInAs(astAnya)
	b := s.browser()
	if code := b.open(startURL("asterfield")); code != "merged" {
		t.Fatalf("the sign-in = %q", code)
	}
	if n := s.countOf(`SELECT count(*) FROM maply.account`); n != 1 {
		t.Fatalf("%d accounts after the sign-in", n)
	}
	// Neither browser from before is signed out.
	for name, x := range map[string]*browser{"Telegram": a, "Google": g, "Asterfield": b} {
		if x.seen()["account"] == "" || x.seen()["account"] != b.seen()["account"] || x.seen()["telegram"] != float64(4242) {
			t.Fatalf("the browser of %s sees %v", name, x.seen())
		}
	}
	if code := s.browser().open(startURL("asterfield")); code != "ok" {
		t.Fatalf("the next sign-in = %q", code)
	}
}

func TestTheAsterfieldCallbackRefusesWhatIsNotItsOwn(t *testing.T) {
	s := setup(t)
	s.on()
	s.asterfield.SignInAs(astAnya)
	none := func(t *testing.T, b *browser, got, want string) {
		t.Helper()
		if got != want || b.cookie(account.SessionCookie) != "" {
			t.Fatalf("= %q with the session %q, want %q and none", got, b.cookie(account.SessionCookie), want)
		}
	}
	t.Run("a swapped state", func(t *testing.T) {
		a, b := s.browser(), s.browser()
		backA, backB := a.begin("asterfield"), b.begin("asterfield")
		none(t, a, a.open(with(backA, "state", backB.Query().Get("state"))), "failed")
	})
	t.Run("a swapped code", func(t *testing.T) {
		// A code of another sign-in: its challenge and nonce are not these.
		a, b := s.browser(), s.browser()
		backA, backB := a.begin("asterfield"), b.begin("asterfield")
		none(t, a, a.open(with(backA, "code", backB.Query().Get("code"))), "failed")
	})
	t.Run("another issuer in the answer", func(t *testing.T) {
		a := s.browser()
		none(t, a, a.open(with(a.begin("asterfield"), "iss", s.google.Issuer)), "failed")
	})
	t.Run("no issuer in the answer", func(t *testing.T) {
		s.move(time.Minute) // past the limiter's window
		a := s.browser()
		none(t, a, a.open(with(a.begin("asterfield"), "iss", "")), "failed")
	})
	t.Run("somebody else's callback", func(t *testing.T) {
		back := s.browser().begin("asterfield")
		victim := s.browser()
		none(t, victim, victim.open(back.String()), "expired")
	})
	for name, edit := range map[string]func(map[string]any){
		"another audience": func(c map[string]any) { c["aud"] = "framy" },
		"another issuer":   func(c map[string]any) { c["iss"] = s.google.Issuer },
		"a swapped nonce":  func(c map[string]any) { c["nonce"] = "of another sign-in" },
		"no nonce":         func(c map[string]any) { delete(c, "nonce") },
		"no sub":           func(c map[string]any) { delete(c, "sub") },
		"nobody at all":    func(c map[string]any) { delete(c, "telegram_id"); delete(c, "telegram_ids"); delete(c, "google_sub") },
	} {
		t.Run(name, func(t *testing.T) {
			s.move(time.Minute)
			s.asterfield.Edit(edit)
			defer s.asterfield.Edit(nil)
			b := s.browser()
			none(t, b, b.open(startURL("asterfield")), "failed")
		})
	}
	t.Run("another key", func(t *testing.T) {
		s.asterfield.Sign(oidctest.SignOtherKey)
		defer s.asterfield.Sign(nil)
		b := s.browser()
		none(t, b, b.open(startURL("asterfield")), "failed")
	})
	t.Run("cancelled", func(t *testing.T) {
		s.move(time.Minute)
		s.asterfield.Cancel()
		defer s.asterfield.SignInAs(astAnya)
		b := s.browser()
		none(t, b, b.open(startURL("asterfield")), "cancelled")
	})
	if n := s.countOf(`SELECT (SELECT count(*) FROM maply.account) + (SELECT count(*) FROM maply.session) + (SELECT count(*) FROM maply.asterfield_link)`); n != 0 {
		t.Fatalf("%d rows of sign-ins that were refused", n)
	}
}

func TestAsterfieldEvents(t *testing.T) {
	s := setup(t)
	// A session from before, by Telegram itself.
	s.telegram.SignInAs(anya)
	native := s.browser()
	s.move(-time.Minute)
	native.open(startURL("telegram"))
	s.move(time.Minute)
	s.on()
	s.asterfield.SignInAs(oidctest.Identity{Sub: "ast-anya", ID: 4242, Name: "Anya Petrova", Username: "anya"})
	in := func() *browser {
		t.Helper()
		b := s.browser()
		if code := b.open(startURL("asterfield")); code != "ok" {
			t.Fatalf("sign-in = %q", code)
		}
		return b
	}
	b := in()

	// What is not the account's, or not for maply, does nothing.
	fake := s.asterfield
	for name, token := range map[string]string{
		"another key":       fake.EventTokenAs("logout+jwt", oidctest.OtherKey(), "ast-anya", "e-key", out),
		"an id_token":       fake.EventTokenAs("JWT", oidctest.Key(), "ast-anya", "e-type", out),
		"another audience":  fake.EventToken("ast-anya", "e-aud", out, func(c map[string]any) { c["aud"] = "framy" }),
		"another issuer":    fake.EventToken("ast-anya", "e-iss", out, func(c map[string]any) { c["iss"] = s.google.Issuer }),
		"expired":           fake.EventToken("ast-anya", "e-exp", out, func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }),
		"old":               fake.EventToken("ast-anya", "e-iat", out, func(c map[string]any) { c["iat"] = time.Now().Add(-time.Hour).Unix() }),
		"no jti":            fake.EventToken("ast-anya", "", out, func(c map[string]any) { delete(c, "jti") }),
		"nothing":           "",
		"a merge of nobody": fake.EventToken("ast-anya", "e-from", map[string]any{account.EventMerged: map[string]any{}}, nil),
	} {
		if status := s.event(token); status != http.StatusBadRequest {
			t.Errorf("%s = %d", name, status)
		}
	}
	if b.me() == nil {
		t.Fatal("a refused event signed the person out")
	}
	if n := s.countOf(`SELECT count(*) FROM maply.asterfield_event`); n != 0 {
		t.Fatalf("%d refused events are remembered: the real ones would be taken for repeats", n)
	}

	// Signed out there of everything: every browser is out, also the one from
	// before there was an Asterfield account.
	token := fake.EventToken("ast-anya", "e-out", out, nil)
	if status := s.event(token); status != http.StatusNoContent || b.me() != nil || native.me() != nil {
		t.Fatalf("sign-out = %d, me %v, the browser from before %v", status, b.me(), native.me())
	}
	// The same event again is heard and does nothing to a newer session.
	s.tick()
	b = in()
	if status := s.event(token); status != http.StatusNoContent || b.me() == nil {
		t.Fatalf("the event again = %d, me %v", status, b.me())
	}
	// Events about nobody maply knows, and of a kind it does not, are done.
	for i, name := range []string{account.EventSignOut, account.EventIdentities, account.EventDeleted, "https://asterfield.dev/events/new"} {
		if status := s.tell("ast-nobody", fmt.Sprintf("e-nobody-%d", i), name, nil); status != http.StatusNoContent {
			t.Errorf("%s about nobody = %d", name, status)
		}
	}

	// Another Telegram is the main one now: the person plays as that one.
	if status := s.tell("ast-anya", "e-main", account.EventIdentities, map[string]any{"telegram_id": 5151, "telegram_ids": []int64{5151, 4242}}); status != http.StatusNoContent {
		t.Fatalf("identities = %d", status)
	}
	if seen := b.seen(); seen["telegram"] != float64(5151) {
		t.Fatalf("after the change the viewer = %v", seen)
	}

	// Two people of Asterfield are one: the browser of the former is out.
	s.move(time.Minute)
	s.asterfield.SignInAs(oidctest.Identity{Sub: "ast-second", Googles: []string{"g-second"}})
	second := in()
	if status := s.tell("ast-anya", "e-merge", account.EventMerged, map[string]any{"from": "ast-second", "telegram_id": 5151, "telegram_ids": []int64{5151, 4242}, "google_sub": []string{"g-second"}}); status != http.StatusNoContent {
		t.Fatalf("merged = %d", status)
	}
	if second.me() != nil || b.me() == nil {
		t.Fatalf("after the merge: %v and %v", second.seen(), b.seen())
	}

	// Deleted there: the account here stays, with who has it in the bot.
	if status := s.tell("ast-anya", "e-del", account.EventDeleted, nil); status != http.StatusNoContent {
		t.Fatalf("deleted = %d", status)
	}
	if b.me() != nil || second.me() != nil {
		t.Fatal("the wrong sessions ended with the deletion")
	}
	if n := s.countOf(`SELECT count(*) FROM maply.asterfield_link`); n != 0 {
		t.Fatal("the sub outlived the account it named")
	}
	if n := s.countOf(`SELECT count(*) FROM maply.account WHERE telegram_user_id IN (4242, 5151)`); n != 2 {
		t.Fatalf("%d accounts are left, want both", n)
	}

	// Without the setting the events wait: Asterfield sends them for a week.
	s.off()
	if status := s.event(fake.EventToken("ast-anya", "e-later", out, nil)); status != http.StatusServiceUnavailable {
		t.Fatalf("an event without the setting = %d", status)
	}
	logs := s.logs.String()
	for _, secret := range []string{"4242", "5151", "ast-", "g-second", "e-main", "e-out", "Anya"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("the log carries %q:\n%s", secret, logs)
		}
	}
}

// With the account's server away nobody signs in anew, and everybody who is
// signed in plays on. An event that cannot be checked is to come again.
func TestTheAsterfieldServerIsAway(t *testing.T) {
	s := setup(t)
	s.on()
	s.asterfield.SignInAs(astAnya)
	b := s.browser()
	b.open(startURL("asterfield"))
	begun := s.browser()
	back := begun.begin("asterfield")

	// A deploy while it is away: maply starts, with no keys in memory.
	s.asterfield.Down(true)
	s.on()
	if b.me() == nil || b.seen()["telegram"] != float64(4242) {
		t.Fatal("a signed-in person was asked for the server that is away")
	}
	if code := s.browser().open(startURL("asterfield")); code != "unavailable" {
		t.Fatalf("a sign-in = %q", code)
	}
	if code := begun.open(back.String()); code != "unavailable" {
		t.Fatalf("a sign-in under way = %q", code)
	}
	token := s.asterfield.EventToken("ast-anya", "a-out", map[string]any{account.EventSignOut: map[string]any{}}, nil)
	if status := s.event(token); status != http.StatusServiceUnavailable || b.me() == nil {
		t.Fatalf("an event = %d", status)
	}
	if status, _ := b.send("POST", "/auth/logout", "{}"); status != http.StatusOK || b.me() != nil {
		t.Fatalf("sign out = %d", status)
	}

	s.asterfield.Down(false)
	s.move(time.Minute)
	if code := b.open(startURL("asterfield")); code != "ok" {
		t.Fatalf("back again = %q\n%s", code, s.logs)
	}
	if status := s.event(token); status != http.StatusNoContent || b.me() != nil {
		t.Fatalf("the event sent again = %d", status)
	}
}

// Pages, tickets and sign-ins from before the change end well.
func TestWhatWasUnderWayWhenAsterfieldCame(t *testing.T) {
	s := setup(t)
	s.telegram.SignInAs(anya)
	site := s.browser()
	site.open(startURL("telegram"))
	app := s.browser()
	tma := "tma " + initData(4242, "Anya")
	_, out := app.send("POST", "/api/account/ticket", "{}", "Authorization", tma)
	ticket := strings.TrimPrefix(out["url"].(string), s.srv.URL+"/#link=")
	s.telegram.SignInAs(oidctest.Identity{ID: 77, Name: "Boris"})
	boris := s.browser()
	back := boris.begin("telegram")

	s.on()
	page := s.asterfield.Issuer + "/account"
	// A sign-in with Telegram that began before comes to its end.
	if code := boris.open(back.String()); code != "ok" || boris.me()["via"] != "telegram" {
		t.Fatalf("a sign-in under way = %q", code)
	}
	// So does a ticket: its Google joins this account, as it said it would.
	phone := s.browser()
	if status, who := phone.send("POST", "/auth/ticket", `{"ticket":"`+ticket+`"}`); status != http.StatusOK || who["name"] != "Anya" {
		t.Fatalf("the ticket = %d %v", status, who)
	}
	_, out = phone.send("POST", "/auth/ticket/confirm", `{"ticket":"`+ticket+`"}`)
	s.google.SignInAs(oidctest.Identity{Sub: "g-anya"})
	if code := phone.open(out["url"].(string)); code != "linked" {
		t.Fatalf("the ticket's callback = %q", code)
	}
	// Buttons of a page loaded before lead to where the sign-ins are now.
	s.asterfield.SignInAs(oidctest.Identity{Sub: "ast-anya", ID: 4242, Name: "Anya Petrova", Googles: []string{"g-anya"}})
	for _, old := range []string{"telegram", "google"} {
		b := s.browser()
		if code := b.open(startURL(old)); code != "ok" || b.me()["via"] != "asterfield" {
			t.Fatalf("the old button %s = %q", old, code)
		}
	}
	if status, out := site.send("POST", "/auth/google/link", `{"return_to":"/"}`); status != http.StatusOK || out["url"] != page {
		t.Fatalf("link = %d %v", status, out)
	}
	// The Mini App needs no ticket: its button opens the Asterfield account.
	if status, out := app.send("POST", "/api/account/ticket", "{}", "Authorization", tma); status != http.StatusOK || out["url"] != page {
		t.Fatalf("ticket = %d %v", status, out)
	}
	if status, out := app.send("GET", "/api/me", "", "Authorization", tma); status != http.StatusOK || out["asterfield"] != page {
		t.Fatalf("the Mini App's me = %d %v", status, out)
	}
	if n := s.countOf(`SELECT count(*) FROM maply.link_ticket WHERE used_at IS NULL`); n != 0 {
		t.Fatalf("%d tickets nobody will use", n)
	}
	for _, x := range []struct {
		b      *browser
		header []string
	}{{site, nil}, {app, []string{"Authorization", tma}}} {
		_, out := x.b.send("GET", "/api/me", "", x.header...)
		if acc, _ := out["account"].(map[string]any); acc["google"] != true || acc["here"] != nil {
			t.Fatalf("nothing is to unlink here = %v", acc)
		}
		if status, out := x.b.send("DELETE", "/api/account/identity/google", "{}", x.header...); status != http.StatusConflict || out["error"] != "moved" {
			t.Fatalf("unlink = %d %v", status, out)
		}
	}
	// Delete is about maply's account and stays maply's.
	if status, out := site.send("DELETE", "/api/account", `{"confirm":"delete"}`); status != http.StatusOK {
		t.Fatalf("delete = %d %v", status, out)
	}
	if n := s.countOf(`SELECT count(*) FROM maply.account WHERE telegram_user_id = 4242`) + s.countOf(`SELECT count(*) FROM maply.asterfield_link`); n != 0 {
		t.Fatal("the account outlived its deletion")
	}
}

// A guest who plays first keeps the game, through this sign-in too.
func TestTheGuestKeepsTheGameThroughAsterfield(t *testing.T) {
	s := setup(t)
	s.on()
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO maply.place (id, status, source, source_id, license, kind, lat, lon, image_key, country_iso, continent, difficulty, reviewed_at)
		 OVERRIDING SYSTEM VALUE VALUES (1, 'used', 'mapillary', 'm1', 'CC-BY-SA-4.0', 'panorama', 50.45, 30.52, 'k1', 'UA', 'europe', 2, now())`,
		`INSERT INTO maply.round (date, day_no, place_id) VALUES ('2026-11-01', 1, 1)`,
		`INSERT INTO maply.site_player (id) VALUES ('11111111-1111-4111-8111-111111111111'), ('22222222-2222-4222-8222-222222222222')`,
		`INSERT INTO maply.site_guess (date, player, lat, lon, answered_at, deadline_at) SELECT '2026-11-01', id, 1, 2, '2026-11-01 09:00Z', '2026-11-02 05:00Z' FROM maply.site_player`,
	} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	s.asterfield.SignInAs(oidctest.Identity{Sub: "ast-gleb", Googles: []string{"g-gleb"}})
	first := s.browser()
	first.setCookie(account.GuestCookie, "11111111-1111-4111-8111-111111111111")
	first.open(startURL("asterfield"))
	if seen := first.seen(); seen["player"] != "11111111-1111-4111-8111-111111111111" || first.cookie(account.GuestCookie) != "" {
		t.Fatalf("the new account's player = %v, guest cookie %q", seen, first.cookie(account.GuestCookie))
	}
	// The same person in another browser with its own guest: asked first.
	second := s.browser()
	second.setCookie(account.GuestCookie, "22222222-2222-4222-8222-222222222222")
	second.open(startURL("asterfield"))
	_, me := second.send("GET", "/api/me", "")
	if g, _ := me["guest"].(map[string]any); g == nil || g["answers"] != float64(1) {
		t.Fatalf("me = %v: the page should ask about one answer", me)
	}
	if status, out := second.send("POST", "/api/account/adopt", `{"take":true}`); status != http.StatusOK || out["answers"] != float64(1) {
		t.Fatalf("adopt = %d %v", status, out)
	}
}

// Without the setting /api/me is what it was, key for key.
func TestMeIsTheSameWithoutAsterfield(t *testing.T) {
	s := setup(t)
	keys := func(m map[string]any) string {
		b, _ := json.Marshal(m)
		return string(b)
	}
	_, guest := s.browser().send("GET", "/api/me", "")
	if got := keys(guest); got != `{"account":null,"available":{"google":true,"telegram":true}}` {
		t.Fatalf("a guest's me = %s", got)
	}
	s.on()
	_, guest = s.browser().send("GET", "/api/me", "")
	if got := keys(guest); got != `{"account":null,"asterfield":"`+s.asterfield.Issuer+`/account","available":{"asterfield":true,"google":true,"telegram":true}}` {
		t.Fatalf("a guest's me with Asterfield = %s", got)
	}
}
