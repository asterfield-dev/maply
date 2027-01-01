// SPDX-License-Identifier: Apache-2.0
package main

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asterfield-dev/maply/internal/account"
	"github.com/asterfield-dev/maply/internal/api"
	"github.com/asterfield-dev/maply/internal/db"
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

func (s *routeStore) Unlink(context.Context, string, string) error                  { return db.ErrLastIdentity }
func (s *routeStore) DeleteSession(context.Context, [32]byte) error                 { return nil }
func (s *routeStore) DeleteTickets(context.Context, string) error                   { return nil }
func (s *routeStore) DeleteSessions(context.Context, string, string) (int64, error) { return 1, nil }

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
