// SPDX-License-Identifier: Apache-2.0
//go:build integration

package account_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/asterfield-dev/maply/internal/account"
	"github.com/asterfield-dev/maply/internal/oidc/oidctest"
)

// in is a new browser signed in through Asterfield as the person.
func (s *stand) in(who oidctest.Identity) *browser {
	s.t.Helper()
	s.asterfield.SignInAs(who)
	b := s.browser()
	if code := b.open(startURL("asterfield")); code != "ok" && code != "merged" {
		s.t.Fatalf("%s signs in = %q\n%s", who.Sub, code, s.logs)
	}
	return b
}

// heard is an event maply has taken.
func (s *stand) heard(sub, jti, name string, body map[string]any) {
	s.t.Helper()
	if status := s.tell(sub, jti, name, body); status != http.StatusNoContent {
		s.t.Fatalf("%s = %d\n%s", jti, status, s.logs)
	}
}

// A way in that was removed is the one a thief was in by. Bob's Google, or his
// Telegram, was in Anna's Asterfield account. It is not any more, and Bob has
// an Asterfield account of his own with it. Nothing of Anna's opens to him,
// whichever came first and whatever maply was told, and she keeps what is hers.
func TestARemovedWayInOpensNothing(t *testing.T) {
	anna := oidctest.Identity{Sub: "ast-anna", ID: 4242, Name: "Anna Ost"}
	withBob := anna
	withBob.Googles = []string{"g-bob"}
	bob := oidctest.Identity{Sub: "ast-bob", Googles: []string{"g-bob"}}
	now := map[string]any{"telegram_id": 4242, "telegram_ids": []int64{4242}, "google_sub": []string{}}

	apart := func(t *testing.T, s *stand, annas any, who oidctest.Identity, bobs ...*browser) {
		t.Helper()
		for i, b := range append(bobs, s.in(who)) {
			if b.seen()["account"] == annas {
				t.Errorf("browser %d of Bob is in Anna's account", i)
			}
		}
	}

	t.Run("his browser is still open", func(t *testing.T) {
		s := setup(t)
		s.on()
		// Bob came in through Anna's own Asterfield account.
		his := s.in(withBob)
		annas := his.seen()["account"]
		s.heard("ast-anna", "e-out", account.EventSignOut, nil)
		s.heard("ast-anna", "e-ids", account.EventIdentities, now)
		if his.me() != nil {
			t.Error("the browser is still signed in")
		}
		s.tick()
		if s.in(anna).seen()["account"] != annas {
			t.Error("Anna lost her account")
		}
		apart(t, s, annas, bob)
	})
	for name, tell := range map[string]func(s *stand){
		"Anna deleted her Asterfield account": func(s *stand) { s.heard("ast-anna", "e-del", account.EventDeleted, nil) },
		"Anna disconnected maply": func(s *stand) {
			s.heard("ast-anna", "e-off", account.EventSignOut, map[string]any{"disconnected": true})
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := setup(t)
			s.on()
			annas := s.in(withBob).seen()["account"]
			tell(s)
			s.tick()
			apart(t, s, annas, bob)
			// She comes back with another number, and finds what is hers.
			anna := anna
			anna.Sub = "ast-anna-again"
			if s.in(anna).seen()["account"] != annas {
				t.Error("Anna lost her account")
			}
		})
	}
	t.Run("he is in before maply hears of it", func(t *testing.T) {
		s := setup(t)
		s.on()
		annas := s.in(withBob).seen()["account"]
		early := s.in(bob)
		if early.seen()["account"] == annas {
			t.Error("the browser that came first is in Anna's account")
		}
		s.heard("ast-anna", "e-out", account.EventSignOut, nil)
		s.heard("ast-anna", "e-ids", account.EventIdentities, now)
		s.tick()
		apart(t, s, annas, bob, early)
		if s.in(anna).seen()["account"] != annas {
			t.Error("Anna lost her account")
		}
	})
	t.Run("the same with a Telegram", func(t *testing.T) {
		s := setup(t)
		s.on()
		anna := oidctest.Identity{Sub: "ast-anna", Googles: []string{"g-anna"}}
		withBob := anna
		withBob.ID, withBob.Name = 5151, "Bob"
		bob := oidctest.Identity{Sub: "ast-bob", ID: 5151, Name: "Bob"}
		annas := s.in(withBob).seen()["account"]
		early := s.in(bob)
		if early.seen()["account"] == annas {
			t.Error("the browser that came first is in Anna's account")
		}
		s.heard("ast-anna", "e-out", account.EventSignOut, nil)
		s.heard("ast-anna", "e-ids", account.EventIdentities, map[string]any{"telegram_ids": []int64{}, "google_sub": []string{"g-anna"}})
		s.tick()
		apart(t, s, annas, bob, early)
		if s.in(anna).seen()["account"] != annas {
			t.Error("Anna lost her account")
		}
	})
	t.Run("his Google was linked in maply before", func(t *testing.T) {
		s := setup(t)
		s.telegram.SignInAs(anya)
		before := s.browser()
		before.open(startURL("telegram"))
		annas := before.seen()["account"]
		s.google.SignInAs(oidctest.Identity{Sub: "g-bob"})
		if code := before.link("google"); code != "linked" {
			t.Fatalf("link = %q", code)
		}
		s.on()
		hers := s.in(anna)
		if hers.seen()["account"] != annas {
			t.Fatal("Anna is somebody else now")
		}
		early := s.in(bob)
		// Her Asterfield account has no such Google to remove, so her page
		// has it. His has nothing: the Telegram is hers there.
		if h, b := fmt.Sprint(hers.me()["here"]), fmt.Sprint(early.me()["here"]); h != "[google]" || b != "<nil>" {
			t.Errorf("to unlink here: %s and %s", h, b)
		}
		if status, out := hers.send("DELETE", "/api/account/identity/google", "{}"); status != http.StatusOK {
			t.Errorf("unlink = %d %v", status, out)
		}
		if left, any := hers.me()["here"]; any {
			t.Errorf("still to unlink here: %v", left)
		}
		s.tick()
		apart(t, s, annas, bob, early)
		if hers.seen()["account"] != annas || s.in(anna).seen()["account"] != annas {
			t.Error("Anna lost her account")
		}
	})
}
