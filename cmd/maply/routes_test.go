// SPDX-License-Identifier: Apache-2.0
package main

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/asterfield-dev/maply/internal/account"
	"github.com/asterfield-dev/maply/internal/api"
	"github.com/asterfield-dev/maply/internal/card"
	"github.com/asterfield-dev/maply/internal/db"
	"github.com/asterfield-dev/maply/internal/oidc/oidctest"
	"github.com/asterfield-dev/maply/web"
)

// routeStore is a store with one signed-in account and nothing else; any
// call it has no answer for is a nil dereference, which fails the test.
type routeStore struct {
	account.Store
	session [32]byte
	deleted string
}

func (s *routeStore) LookupSession(_ context.Context, hash [32]byte, now time.Time) (db.SessionAccount, bool, error) {
	if hash != s.session {
		return db.SessionAccount{}, false, nil
	}
	a := db.Account{ID: "00000000-0000-4000-8000-000000000001", GoogleSub: "g"}
	return db.SessionAccount{Session: db.Session{Hash: hash, AccountID: a.ID, Via: db.KindGoogle, Expires: now.Add(time.Hour)}, Account: a}, true, nil
}

func (s *routeStore) AccountView(_ context.Context, id string) (db.AccountView, bool, error) {
	return db.AccountView{Account: db.Account{ID: id, GoogleSub: "g"}}, true, nil
}

func (s *routeStore) DeleteAccount(_ context.Context, id, _ string) error { s.deleted = id; return nil }

func (s *routeStore) Unlink(context.Context, string, string) error               { return db.ErrLastIdentity }
func (s *routeStore) DeleteSession(context.Context, [32]byte) error              { return nil }
func (s *routeStore) SignOutEverywhere(context.Context, string, time.Time) error { return nil }

// Every address of the account answers from its own handler when it comes in
// through the whole service. A handler tested alone says nothing about the
// mux in front of it: DELETE /api/account was redirected to /api/account/,
// which nobody serves, and no account could be deleted.
func TestAccountRoutesReachTheirHandlers(t *testing.T) {
	token := strings.Repeat("a", 43)
	for _, c := range []struct {
		method, path, body string
		status             int
		// want is in the body, or in the Location of a redirect.
		want string
	}{
		{"GET", "/api/me", "", http.StatusOK, `"google":true`},
		{"POST", "/api/account/adopt", `{"take":false}`, http.StatusOK, `"answers":0`},
		{"POST", "/api/account/ticket", `{}`, http.StatusUnauthorized, `"unauthorized"`},
		{"POST", "/api/account/lang", `{"lang":"en"}`, http.StatusConflict, `"no_telegram"`},
		{"DELETE", "/api/account/identity/google", `{}`, http.StatusConflict, `"last_identity"`},
		{"DELETE", "/api/account", `{"confirm":"delete"}`, http.StatusOK, `"ok":true`},
		{"DELETE", "/api/account?lang=ru", `{"confirm":"delete"}`, http.StatusOK, `"ok":true`},
		{"GET", "/auth/telegram/start", "", http.StatusSeeOther, "/?auth=unavailable"},
		{"GET", "/auth/telegram/callback", "", http.StatusSeeOther, "/?auth=expired"},
		{"POST", "/auth/google/link", `{}`, http.StatusServiceUnavailable, `"unavailable"`},
		{"GET", "/auth/asterfield/start", "", http.StatusSeeOther, "/?auth=unavailable"},
		{"GET", "/auth/asterfield/callback", "", http.StatusSeeOther, "/?auth=expired"},
		{"POST", "/auth/asterfield/events", "", http.StatusServiceUnavailable, `"unavailable"`},
		{"POST", "/auth/logout", `{}`, http.StatusOK, `"ok":true`},
		{"POST", "/auth/logout/all", `{}`, http.StatusOK, `"ok":true`},
		{"POST", "/auth/ticket", `{}`, http.StatusBadRequest, `"bad_request"`},
		{"POST", "/auth/ticket/confirm", `{}`, http.StatusBadRequest, `"bad_request"`},
	} {
		store := &routeStore{session: sha256.Sum256([]byte(token))}
		accounts := account.New(account.Config{Store: store, Key: []byte("k"), AppURL: "https://maply.test"})
		game := (&api.Server{Accounts: accounts}).Handler()
		app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Errorf("%s %s went to the app", c.method, c.path) })
		h := routes(game, accounts, app, nil, app)

		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.AddCookie(&http.Cookie{Name: account.SessionCookie, Value: token})
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		got := rr.Body.String()
		if rr.Code/100 == 3 {
			got = rr.Header().Get("Location")
		}
		if rr.Code != c.status || !strings.Contains(got, c.want) {
			t.Errorf("%s %s = %d %s, want %d with %s", c.method, c.path, rr.Code, strings.TrimSpace(got), c.status, c.want)
		}
		if strings.HasPrefix(c.path, "/api/account?") && store.deleted == "" {
			t.Errorf("%s %s deleted nothing", c.method, c.path)
		}
	}
}

// maply moved once, and its old name leads to the same service for messages
// in chats and pages that are open. What is asked by that name gets the same
// answer as by the name of APP_URL, and nothing in it names the old one. Only
// a sign-in cannot begin there: it comes back to the name of APP_URL, and its
// cookie stays behind, so the redirect rule in docs/releases.md has its start.
func TestAskedByTheOldName(t *testing.T) {
	const old, now = "maply.old.test", "maply.test"
	token := strings.Repeat("a", 43)
	fake := oidctest.Start(t, "maply", "secret", false)
	fake.Asterfield = true
	accounts := account.New(account.Config{Store: &routeStore{session: sha256.Sum256([]byte(token))}, Key: []byte("k"), AppURL: "https://" + now + "/"})
	accounts.SetAsterfield(account.Asterfield(fake.Issuer, "https://"+now+"/", "maply", "secret"), fake.Issuer)
	app, err := web.HandlerWithMeta("https://"+now+"/", nil, accounts.Silent)
	if err != nil {
		t.Fatal(err)
	}
	none := http.HandlerFunc(http.NotFound)
	h := routes((&api.Server{Accounts: accounts}).Handler(), accounts, app, (&card.Service{}).Handler(), none)
	ask := func(host, method, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	session := &http.Cookie{Name: account.SessionCookie, Value: token}
	for path, status := range map[string]int{
		"GET /": 200, "GET /today": 200, "GET /play": 200, "GET /days/14": 200, "GET /u/oksana": 200, "GET /p/oksana": 200, "GET /party/K7QF": 200,
		"GET /app.js": 200, "GET /texts/en.json": 200, "GET /favicon.ico": 200, "GET /robots.txt": 404, "GET /sitemap.xml": 404,
		"GET /privacy": 200, "GET /about": 200, "GET /api/me": 200, "POST /auth/google/link": 200, "POST /auth/asterfield/events": 400,
		"POST /auth/logout": 200, "GET /card/img/AAAAAAAAAAAAAAAAAAAAAA.jpg": 404, "GET /img/none": 404, "GET /og/day/none": 404,
	} {
		method, path, _ := strings.Cut(path, " ")
		got, want := ask(old, method, path, session), ask(now, method, path, session)
		if got.Code != status || want.Code != status || got.Body.String() != want.Body.String() {
			t.Errorf("%s %s = %d by the old name and %d by the new one, want the same %d", method, path, got.Code, want.Code, status)
		}
		if strings.Contains(got.Body.String(), old) {
			t.Errorf("%s %s names the old name", method, path)
		}
	}

	start := ask(old, "GET", "/auth/asterfield/start?return_to=/days")
	to, err := url.Parse(start.Header().Get("Location"))
	if err != nil || to.Query().Get("redirect_uri") != "https://"+now+"/auth/asterfield/callback" {
		t.Fatalf("a sign-in begun by the old name goes to %s", to)
	}
	flow := start.Result().Cookies()
	if len(flow) != 1 || flow[0].Name != account.FlowCookie || flow[0].Domain != "" {
		t.Fatalf("its cookies = %v, want one that stays at its name", flow)
	}
	back := ask(now, "GET", "/auth/asterfield/callback?code=c&state="+url.QueryEscape(to.Query().Get("state"))+"&iss="+url.QueryEscape(fake.Issuer))
	if got := back.Header().Get("Location"); got != "/?auth=expired" {
		t.Fatalf("it comes back with %q: the rule needs no start any more", got)
	}
}

// A page tries to sign its visitor in by itself only when Asterfield says that
// somebody is there, and nobody is here or has just left. Everybody else gets
// the same bytes as without the account.
func TestWhoGetsTheSilentPage(t *testing.T) {
	page := func(asterfield bool, cookies ...string) string {
		accounts := account.New(account.Config{Store: &routeStore{}, Key: []byte("k"), AppURL: "https://maply.test"})
		if asterfield {
			accounts.SetAsterfield(account.Asterfield("https://account.test", "https://maply.test", "maply", "secret"), "https://account.test")
		}
		app, err := web.HandlerWithMeta("https://maply.test", nil, accounts.Silent)
		if err != nil {
			t.Fatal(err)
		}
		none := http.HandlerFunc(http.NotFound)
		req := httptest.NewRequest("GET", "/today", nil)
		for _, c := range cookies {
			name, value, _ := strings.Cut(c, "=")
			req.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		rr := httptest.NewRecorder()
		routes(none, accounts, app, none, none).ServeHTTP(rr, req)
		return rr.Body.String()
	}
	const mark = account.MarkCookie + "=1"
	plain := page(false)
	if strings.Contains(plain, `<script src="/silent.js`) {
		t.Fatal("the plain page begins with silent.js")
	}
	if !strings.Contains(page(true, mark), `<script src="/silent.js`) {
		t.Fatal("somebody signed in to Asterfield gets a page without silent.js")
	}
	session := account.SessionCookie + "=" + strings.Repeat("a", 43)
	for name, got := range map[string]string{
		"a guest without the mark":  page(true),
		"somebody signed in":        page(true, mark, session),
		"somebody who signed out":   page(true, mark, account.OutCookie+"=1"),
		"a site without Asterfield": page(false, mark),
	} {
		if got != plain {
			t.Errorf("%s gets another page", name)
		}
	}
}
