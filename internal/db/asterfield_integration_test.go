// SPDX-License-Identifier: Apache-2.0
//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var eventNo int

// at is the clock of Asterfield in these tests, which a sign-in and an event
// take as it is: what comes later is at.Add.
var at = time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)

// told applies an event with an id of its own.
func told(t *testing.T, s *Store, ev AsterfieldEvent, rules Rules) {
	t.Helper()
	eventNo++
	if ev.At.IsZero() {
		ev.At = at
	}
	ev.ID = fmt.Sprintf("%s-%d-%d", t.Name(), time.Now().UnixNano(), eventNo)
	if fresh, err := s.ApplyAsterfield(context.Background(), ev, rules); err != nil || !fresh {
		t.Fatalf("event %s = %v, %v", ev.Kind, fresh, err)
	}
}

func enter(t *testing.T, s *Store, p AsterfieldPerson, guest string, rules Rules) (Account, AsterfieldResult) {
	t.Helper()
	acc, res, err := s.SignInAsterfield(context.Background(), AsterfieldSignIn{AsterfieldPerson: p, At: at.Add(time.Hour)}, guest, rules)
	if err != nil {
		t.Fatalf("sign in %+v: %v", p, err)
	}
	return acc, res
}

// own is an account made by maply's own sign-in, with a session.
func own(t *testing.T, s *Store, session byte, ids ...Identity) Account {
	t.Helper()
	ctx := context.Background()
	a, _, err := s.SignIn(ctx, ids[0], "", closedRules)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[1:] {
		if res, err := s.Link(ctx, a.ID, id, closedRules); err != nil || res != Linked {
			t.Fatalf("link = %v %v", res, err)
		}
	}
	browserOf(t, s, session, a.ID, ids[0].Kind, "")
	a, _, _ = s.AccountByID(ctx, a.ID)
	return a
}

func browserOf(t *testing.T, s *Store, session byte, accountID, via, sub string) {
	t.Helper()
	if err := s.CreateSession(context.Background(), Session{Hash: [32]byte{session}, AccountID: accountID, Via: via, AsterfieldSub: sub,
		Created: at, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

// sees is the account a browser is signed in to, empty for none.
func sees(t *testing.T, s *Store, session byte) string {
	t.Helper()
	x, ok, err := s.LookupSession(context.Background(), [32]byte{session}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return x.AccountID
}

func threePeople(t *testing.T, s *Store) {
	t.Helper()
	for id, name := range map[int64]string{1: "Anya", 2: "Boris", 3: "Vera"} {
		person(t, s, id, name)
	}
}

func TestAsterfieldFindsWhoMaplyKnows(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	threePeople(t, s)
	tgOnly := own(t, s, 1, telegramID(1))
	both := own(t, s, 2, telegramID(2), googleID("g-2"))
	gOnly := own(t, s, 3, googleID("g-3"))

	for _, c := range []struct {
		name string
		p    AsterfieldPerson
		want Account
	}{
		{"by the main Telegram", AsterfieldPerson{Sub: "s-1", TelegramIDs: []int64{1}}, tgOnly},
		{"by Google when there is no Telegram", AsterfieldPerson{Sub: "s-2", GoogleSubs: []string{"g-2"}}, both},
		{"by the second of two Googles", AsterfieldPerson{Sub: "s-3", GoogleSubs: []string{"g-new", "g-3"}}, gOnly},
		// Another Asterfield account of the same person, made with Telegram.
		{"by Telegram beside another sub", AsterfieldPerson{Sub: "s-2b", TelegramIDs: []int64{2}}, both},
	} {
		acc, res := enter(t, s, c.p, "", closedRules)
		if acc.ID != c.want.ID || res.Created || res.Merged {
			t.Errorf("%s = %+v %+v, want %s", c.name, acc, res, c.want.ID)
		}
		if acc.TelegramUserID != c.want.TelegramUserID || acc.GoogleSub != c.want.GoogleSub {
			t.Errorf("%s changed the account's sign-ins: %+v", c.name, acc)
		}
		// The sub alone finds them from now on.
		if again, res := enter(t, s, c.p, "", closedRules); again.ID != c.want.ID || res.Created {
			t.Errorf("%s, again = %+v %+v", c.name, again, res)
		}
	}
	// The browsers from before are all still signed in.
	for session, a := range map[byte]Account{1: tgOnly, 2: both, 3: gOnly} {
		if got := sees(t, s, session); got != a.ID {
			t.Errorf("browser %d sees %q, want %q", session, got, a.ID)
		}
	}
	// Taking the setting away takes everything back: maply's own sign-ins
	// open the same accounts, by the second Google too.
	for id, want := range map[Identity]string{telegramID(1): tgOnly.ID, googleID("g-2"): both.ID, googleID("g-3"): gOnly.ID, googleID("g-new"): gOnly.ID} {
		if a, created, err := s.SignIn(ctx, id, "", closedRules); err != nil || created || a.ID != want {
			t.Errorf("maply's own sign-in %+v = %+v %v %v, want %s", id, a, created, err, want)
		}
	}

	// Somebody new, with a guest's game in the browser.
	exec(t, s, `INSERT INTO maply.site_player (id) VALUES ($1)`, guestA)
	fresh, res := enter(t, s, AsterfieldPerson{Sub: "s-9", TelegramIDs: []int64{3}, GoogleSubs: []string{"g-9"}}, guestA, closedRules)
	if !res.Created || fresh.TelegramUserID != 3 || fresh.GoogleSub != "g-9" || fresh.Player != guestA {
		t.Errorf("a new person = %+v %+v", fresh, res)
	}
	for _, p := range []AsterfieldPerson{{Sub: "s-0"}, {TelegramIDs: []int64{1}}, {Sub: "s", TelegramIDs: []int64{-1}}, {Sub: "s", GoogleSubs: []string{""}}} {
		if a, _, err := s.SignInAsterfield(ctx, AsterfieldSignIn{AsterfieldPerson: p, At: at}, "", closedRules); err == nil {
			t.Errorf("%+v signed in as %+v", p, a)
		}
	}
}

// Telegram and Google of one Asterfield account lead to two accounts of
// maply: they are one person's and become one, as a link on the site makes
// them, unless each is a Telegram player.
func TestAsterfieldJoinsTwoAccountsOfOnePerson(t *testing.T) {
	ctx := context.Background()
	deadline := time.Date(2026, time.November, 1, 17, 0, 0, 0, time.UTC)

	t.Run("Telegram and Google", func(t *testing.T) {
		s := testStore(t)
		seedRound(t, s)
		threePeople(t, s)
		a := own(t, s, 1, telegramID(1))
		siteAnswer(t, s, guestA, 9, 0)
		b, _, err := s.SignIn(ctx, googleID("g-1"), guestA, openRules(deadline))
		if err != nil {
			t.Fatal(err)
		}
		browserOf(t, s, 2, b.ID, KindGoogle, "")
		if _, err := s.EnsureAccountPersona(ctx, b.ID, "Anna"); err != nil {
			t.Fatal(err)
		}
		acc, res := enter(t, s, AsterfieldPerson{Sub: "s-1", TelegramIDs: []int64{1}, GoogleSubs: []string{"g-1"}}, "", openRules(deadline))
		if acc.ID != a.ID || !res.Merged || res.Created || acc.GoogleSub != "g-1" || acc.Player != guestA {
			t.Fatalf("joined = %+v %+v", acc, res)
		}
		if _, ok, _ := s.AccountByID(ctx, b.ID); ok {
			t.Fatal("the Google account is still there")
		}
		// The day is open and the answer blind: it is the person's answer in
		// Telegram now, as with a link.
		if n := countOf(t, s, `SELECT count(*) FROM maply.guess WHERE user_id = 1 AND context = 'site'`); n != 1 {
			t.Fatal("the blind answer did not become the Telegram player's")
		}
		// Nobody was signed out, in either account's browser.
		if sees(t, s, 1) != a.ID || sees(t, s, 2) != a.ID {
			t.Fatalf("the browsers see %q and %q, want %q", sees(t, s, 1), sees(t, s, 2), a.ID)
		}
		if n := countOf(t, s, `SELECT count(*) FROM maply.persona WHERE account_id IS NOT NULL`); n != 0 {
			t.Fatal("the Google account's profile did not move")
		}
	})

	t.Run("after the deadline the answer stays a late site row", func(t *testing.T) {
		s := testStore(t)
		seedRound(t, s)
		threePeople(t, s)
		siteAnswer(t, s, guestA, 9, 0)
		if _, _, err := s.SignIn(ctx, googleID("g-1"), guestA, openRules(deadline)); err != nil {
			t.Fatal(err)
		}
		late := openRules(deadline)
		late.Now = deadline.Add(5 * time.Minute)
		enter(t, s, AsterfieldPerson{Sub: "s-1", TelegramIDs: []int64{1}, GoogleSubs: []string{"g-1"}}, "", late)
		if g, sg := countOf(t, s, `SELECT count(*) FROM maply.guess`), countOf(t, s, `SELECT count(*) FROM maply.site_guess WHERE late`); g != 0 || sg != 1 {
			t.Fatalf("%d Telegram answers and %d late ones, want 0 and 1", g, sg)
		}
	})

	t.Run("a closed day is not rewritten", func(t *testing.T) {
		s := testStore(t)
		seedRound(t, s)
		threePeople(t, s)
		exec(t, s, `INSERT INTO maply.guess (date, user_id, context, lat, lon, answered_at, deadline_at)
		            VALUES ('2026-11-01', 1, 'dm', 1, 2, '2026-11-01 12:00Z', '2026-11-01 17:00Z')`)
		own(t, s, 1, telegramID(1))
		siteAnswer(t, s, guestA, 9, 0)
		siteAnswer(t, s, guestB, 8, 0)
		if _, _, err := s.SignIn(ctx, googleID("g-1"), guestA, closedRules); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.SignIn(ctx, googleID("g-2"), guestB, closedRules); err != nil {
			t.Fatal(err)
		}
		exec(t, s, `INSERT INTO maply.day_closed (date) VALUES ('2026-11-01')`)
		acc, res := enter(t, s, AsterfieldPerson{Sub: "s-1", TelegramIDs: []int64{1}, GoogleSubs: []string{"g-1", "g-2"}}, "", openRules(deadline))
		if !res.Merged {
			t.Fatalf("not joined: %+v", res)
		}
		if g, sg := countOf(t, s, `SELECT count(*) FROM maply.guess WHERE lat = 1`), countOf(t, s, `SELECT count(*) FROM maply.site_guess WHERE NOT late`); g != 1 || sg != 2 {
			t.Fatalf("the closed day has %d Telegram and %d site answers, want 1 and 2 untouched", g, sg)
		}
		// Both Googles' history is here, though an account has room for one
		// number; the other one still opens it when maply signs in by itself.
		if players, _ := s.AccountPlayers(ctx, acc.ID); len(players) != 2 {
			t.Fatalf("players = %v", players)
		}
		for _, g := range []string{"g-1", "g-2"} {
			if a, ok, err := s.AccountOf(ctx, googleID(g)); err != nil || !ok || a.ID != acc.ID {
				t.Fatalf("%s opens %+v %v %v", g, a, ok, err)
			}
		}
		// Unlinked in maply, neither does.
		if err := s.Unlink(ctx, acc.ID, KindGoogle); err != nil {
			t.Fatal(err)
		}
		for _, g := range []string{"g-1", "g-2"} {
			if _, ok, _ := s.AccountOf(ctx, googleID(g)); ok {
				t.Fatalf("%s opens the account it was unlinked from", g)
			}
		}
	})

	t.Run("two Telegram players stay two", func(t *testing.T) {
		s := testStore(t)
		threePeople(t, s)
		a := own(t, s, 1, telegramID(1))
		b := own(t, s, 2, telegramID(2), googleID("g-2"))
		acc, res := enter(t, s, AsterfieldPerson{Sub: "s-1", TelegramIDs: []int64{1}, GoogleSubs: []string{"g-2"}}, "", closedRules)
		// The Google is theirs, and leads to the other player no more.
		if acc.ID != a.ID || res.Merged || acc.GoogleSub != "g-2" {
			t.Fatalf("= %+v %+v, want the main Telegram's %s", acc, res, a.ID)
		}
		if kept, ok, _ := s.AccountByID(ctx, b.ID); !ok || kept.TelegramUserID != 2 || kept.GoogleSub != "" || sees(t, s, 2) != b.ID {
			t.Fatalf("the other player's account = %+v %v", kept, ok)
		}
	})

	// Google leads to another Telegram's account. Who plays in the bot is
	// that player on the site too; who never did comes to what they had.
	t.Run("a player of the bot without an account", func(t *testing.T) {
		s := testStore(t)
		seedRound(t, s)
		threePeople(t, s)
		b := own(t, s, 2, telegramID(2), googleID("g-2"))
		p := AsterfieldPerson{Sub: "s-1", TelegramIDs: []int64{1}, GoogleSubs: []string{"g-2"}}
		if acc, _ := enter(t, s, p, "", closedRules); acc.ID != b.ID || acc.TelegramUserID != 2 {
			t.Fatalf("never played: %+v, want %s", acc, b.ID)
		}
		if acc, _ := enter(t, s, p, "", closedRules); acc.ID != b.ID {
			t.Fatalf("the second time: %+v, want %s again", acc, b.ID)
		}
		exec(t, s, `INSERT INTO maply.guess (date, user_id, context, lat, lon, answered_at, deadline_at)
		            VALUES ('2026-11-01', 3, 'dm', 1, 2, '2026-11-01 12:00Z', '2026-11-01 17:00Z')`)
		acc, res := enter(t, s, AsterfieldPerson{Sub: "s-3", TelegramIDs: []int64{3}, GoogleSubs: []string{"g-2"}}, "", closedRules)
		if !res.Created || acc.TelegramUserID != 3 {
			t.Fatalf("plays in the bot: %+v %+v", acc, res)
		}
	})
}

func TestAsterfieldChangesOfSignIns(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, p AsterfieldPerson, had ...Identity) (*Store, Account) {
		s := testStore(t)
		threePeople(t, s)
		own(t, s, 1, had...)
		acc, _ := enter(t, s, p, "", closedRules)
		browserOf(t, s, 9, acc.ID, ViaAsterfield, p.Sub)
		return s, acc
	}
	identities := func(p AsterfieldPerson) AsterfieldEvent {
		return AsterfieldEvent{Kind: AsterfieldIdentities, Person: p}
	}

	t.Run("a Telegram is connected", func(t *testing.T) {
		s, a := setup(t, AsterfieldPerson{Sub: "s", GoogleSubs: []string{"g"}}, googleID("g"))
		told(t, s, identities(AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}}), closedRules)
		got, _, _ := s.AccountByID(ctx, a.ID)
		if got.TelegramUserID != 1 || got.GoogleSub != "g" || sees(t, s, 9) != a.ID || sees(t, s, 1) != a.ID {
			t.Fatalf("= %+v, browsers %q %q", got, sees(t, s, 9), sees(t, s, 1))
		}
	})
	t.Run("the Telegram connected has an account", func(t *testing.T) {
		s, a := setup(t, AsterfieldPerson{Sub: "s", GoogleSubs: []string{"g"}}, googleID("g"))
		b := own(t, s, 2, telegramID(1))
		told(t, s, identities(AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}}), closedRules)
		if _, ok, _ := s.AccountByID(ctx, a.ID); ok {
			t.Fatal("two accounts of one person")
		}
		if got, _, _ := s.AccountByID(ctx, b.ID); got.GoogleSub != "g" || sees(t, s, 9) != b.ID || sees(t, s, 1) != b.ID || sees(t, s, 2) != b.ID {
			t.Fatalf("= %+v, browsers %q %q %q", got, sees(t, s, 9), sees(t, s, 1), sees(t, s, 2))
		}
	})
	t.Run("another Telegram is the main one", func(t *testing.T) {
		s, a := setup(t, AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1, 2}, GoogleSubs: []string{"g"}}, telegramID(1), googleID("g"))
		told(t, s, identities(AsterfieldPerson{Sub: "s", TelegramIDs: []int64{2, 1}}), closedRules)
		b, ok, _ := s.AccountOf(ctx, telegramID(2))
		if !ok || b.ID == a.ID || sees(t, s, 9) != b.ID {
			t.Fatalf("the second Telegram's account = %+v %v, the browser sees %q", b, ok, sees(t, s, 9))
		}
		// The first player is there still, with the browser from before. The
		// Google goes with the person.
		if got, _, _ := s.AccountByID(ctx, a.ID); got.TelegramUserID != 1 || got.GoogleSub != "" || b.GoogleSub != "g" || sees(t, s, 1) != a.ID {
			t.Fatalf("the first Telegram's = %+v, the second's %+v", got, b)
		}
		told(t, s, identities(AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1, 2}}), closedRules)
		if sees(t, s, 9) != a.ID {
			t.Fatalf("back to the first one: the browser sees %q, want %q", sees(t, s, 9), a.ID)
		}
	})
	t.Run("the Telegram is removed", func(t *testing.T) {
		s, a := setup(t, AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}, GoogleSubs: []string{"g"}}, telegramID(1), googleID("g"))
		told(t, s, identities(AsterfieldPerson{Sub: "s"}), closedRules)
		got, _, _ := s.AccountByID(ctx, a.ID)
		if got.TelegramUserID != 0 || got.GoogleSub != "g" || sees(t, s, 9) != a.ID {
			t.Fatalf("= %+v, the browser sees %q", got, sees(t, s, 9))
		}
		// As with an unlink, what that Telegram had opened ends.
		if sees(t, s, 1) != "" {
			t.Fatal("a browser signed in with the removed Telegram is still in")
		}
	})
	t.Run("the Telegram is replaced", func(t *testing.T) {
		s, a := setup(t, AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}}, telegramID(1))
		told(t, s, identities(AsterfieldPerson{Sub: "s", TelegramIDs: []int64{2}}), closedRules)
		if got, _, _ := s.AccountByID(ctx, a.ID); got.TelegramUserID != 2 || sees(t, s, 9) != a.ID || sees(t, s, 1) != "" {
			t.Fatalf("= %+v, browsers %q %q", got, sees(t, s, 9), sees(t, s, 1))
		}
	})
	t.Run("the only sign-in maply knew is removed", func(t *testing.T) {
		s, a := setup(t, AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}}, telegramID(1))
		told(t, s, identities(AsterfieldPerson{Sub: "s"}), closedRules)
		if got, ok, _ := s.AccountByID(ctx, a.ID); !ok || got.TelegramUserID != 0 || sees(t, s, 1) != "" {
			t.Fatalf("= %+v %v, the browser of that Telegram sees %q", got, ok, sees(t, s, 1))
		}
		// It waits for them, and for nobody who has that Telegram now.
		if acc, res := enter(t, s, AsterfieldPerson{Sub: "s-2", TelegramIDs: []int64{1}}, "", closedRules); !res.Created || acc.ID == a.ID {
			t.Fatalf("somebody else with the Telegram is %+v %+v", acc, res)
		}
		if acc, _ := enter(t, s, AsterfieldPerson{Sub: "s", GoogleSubs: []string{"g"}}, "", closedRules); acc.ID != a.ID || acc.GoogleSub != "g" {
			t.Fatalf("they came back as %+v, want %s", acc, a.ID)
		}
	})
	t.Run("a Google is removed", func(t *testing.T) {
		s, a := setup(t, AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}, GoogleSubs: []string{"g"}}, googleID("g"), telegramID(1))
		// Not told is not removed.
		told(t, s, identities(AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}}), closedRules)
		if got, _, _ := s.AccountByID(ctx, a.ID); got.GoogleSub != "g" {
			t.Fatalf("a Google nobody spoke of went: %+v", got)
		}
		told(t, s, identities(AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}, GoogleSubs: []string{}}), closedRules)
		if got, _, _ := s.AccountByID(ctx, a.ID); got.GoogleSub != "" || got.TelegramUserID != 1 || sees(t, s, 1) != "" || sees(t, s, 9) != a.ID {
			t.Fatalf("= %+v, browsers %q %q", got, sees(t, s, 1), sees(t, s, 9))
		}
		if _, ok, _ := s.AccountOf(ctx, googleID("g")); ok {
			t.Fatal("the removed Google still opens the account")
		}
	})
	// A sign-in linked in maply that Asterfield never had is not removed by
	// its silence.
	t.Run("a Telegram Asterfield does not have stays", func(t *testing.T) {
		s, a := setup(t, AsterfieldPerson{Sub: "s", GoogleSubs: []string{"g"}}, googleID("g"), telegramID(1))
		told(t, s, identities(AsterfieldPerson{Sub: "s", GoogleSubs: []string{"g", "g-2"}}), closedRules)
		if got, _, _ := s.AccountByID(ctx, a.ID); got.TelegramUserID != 1 || sees(t, s, 1) != a.ID {
			t.Fatalf("= %+v", got)
		}
	})
	t.Run("somebody maply does not know", func(t *testing.T) {
		s := testStore(t)
		told(t, s, identities(AsterfieldPerson{Sub: "nobody", TelegramIDs: []int64{77}}), closedRules)
		if n := countOf(t, s, `SELECT (SELECT count(*) FROM maply.account) + (SELECT count(*) FROM maply.asterfield_link) + (SELECT count(*) FROM core.person)`); n != 0 {
			t.Fatal("an event about a stranger was written down")
		}
	})
}

// open is a browser signed in through Asterfield at a time, in a session of
// its own there.
func open(s *Store, session byte, sub, sid string, when time.Time) error {
	return s.CreateSession(context.Background(), Session{Hash: [32]byte{session}, Via: ViaAsterfield, AsterfieldSub: sub, AsterfieldSID: sid,
		Created: when, Expires: time.Now().Add(time.Hour)})
}

func TestAsterfieldSignOut(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	threePeople(t, s)
	// Anya has a browser from before, two through Asterfield and one in the
	// account of her other Telegram. Vera has nothing to do with it.
	a := own(t, s, 1, telegramID(1), googleID("g"))
	own(t, s, 2, telegramID(2))
	own(t, s, 3, telegramID(3))
	p := AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1, 2}, GoogleSubs: []string{"g"}}
	enter(t, s, p, "", closedRules)
	for session, sid := range map[byte]string{4: "sid-4", 5: "sid-5"} {
		if err := open(s, session, "s", sid, at); err != nil {
			t.Fatal(err)
		}
	}
	in := func(name string, want ...byte) {
		t.Helper()
		var got []byte
		for i := byte(1); i < 10; i++ {
			if sees(t, s, i) != "" {
				got = append(got, i)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: signed in are %v, want %v", name, got, want)
		}
	}
	out := func(sid string, when time.Time) AsterfieldEvent {
		return AsterfieldEvent{Kind: AsterfieldSignOut, Person: AsterfieldPerson{Sub: "s"}, SID: sid, At: when}
	}
	refused := func(sid string, when time.Time) {
		t.Helper()
		if _, _, err := s.SignInAsterfield(ctx, AsterfieldSignIn{AsterfieldPerson: p, SID: sid, At: when}, "", closedRules); !errors.Is(err, ErrSignedOut) {
			t.Fatalf("a sign-in of %s at %s = %v", sid, when, err)
		}
		if err := open(s, 9, "s", sid, when); !errors.Is(err, ErrSignedOut) {
			t.Fatalf("a session of %s at %s = %v", sid, when, err)
		}
	}
	in("before", 1, 2, 3, 4, 5)

	told(t, s, out("sid-4", at), closedRules)
	in("one browser is out", 1, 2, 3, 5)
	refused("sid-4", at)
	told(t, s, out("sid-unknown", at), closedRules)
	in("a browser maply never saw is out", 1, 2, 3, 5)

	// Of everything, in the second the last one began and heard late: whoever
	// signed in since stays.
	if err := open(s, 6, "s", "sid-5", at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	ev := out("", at.Add(time.Second))
	ev.ID = "once-" + a.ID
	if err := open(s, 7, "s", "sid-5", at.Add(time.Second+300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.ApplyAsterfield(ctx, ev, closedRules); err != nil || !fresh {
		t.Fatalf("sign out = %v %v", fresh, err)
	}
	in("out of everything", 3, 6)
	refused("sid-5", at.Add(time.Second))
	if fresh, err := s.ApplyAsterfield(ctx, ev, closedRules); err != nil || fresh {
		t.Fatalf("the same event again = %v %v", fresh, err)
	}
	// An older one comes after it.
	told(t, s, out("", at), closedRules)
	in("an older sign-out", 3, 6)
	refused("sid-5", at.Add(time.Second))

	// The sign-out of somebody maply does not know yet: they are on their way.
	told(t, s, AsterfieldEvent{Kind: AsterfieldSignOut, Person: AsterfieldPerson{Sub: "s-new"}, At: at}, closedRules)
	if _, _, err := s.SignInAsterfield(ctx, AsterfieldSignIn{AsterfieldPerson: AsterfieldPerson{Sub: "s-new", GoogleSubs: []string{"g-new"}}, At: at}, "", closedRules); !errors.Is(err, ErrSignedOut) {
		t.Fatalf("a first sign-in from before the sign-out = %v", err)
	}
	// What is kept of it goes when no sign-in can be on its way any more, and
	// the last one of everything of somebody in maply when no event can.
	for _, x := range []struct {
		age  string
		want int
	}{{"0", 4}, {"2 hours", 1}, {"9 days", 0}} {
		exec(t, s, `UPDATE maply.asterfield_out SET received_at = now() - $1::text::interval`, x.age)
		if err := s.DeleteExpired(ctx, time.Now().Add(-24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if n := countOf(t, s, `SELECT count(*) FROM maply.asterfield_out`); n != x.want {
			t.Fatalf("%d sign-outs are kept after %s, want %d", n, x.age, x.want)
		}
	}
	if got, ok, _ := s.AccountByID(ctx, a.ID); !ok || got.TelegramUserID != 1 || got.GoogleSub != "g" {
		t.Fatalf("a sign-out changed the account: %+v", got)
	}
}

// Something was removed in Asterfield, and maply hears of the sign-out that
// came with it last. It knows of that no more, so the sign-out says whose it is.
func TestAsterfieldSignOutOfWhatIsGone(t *testing.T) {
	s := testStore(t)
	threePeople(t, s)
	p := AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1, 2}, GoogleSubs: []string{"g"}, Version: 4}
	own(t, s, 1, telegramID(1))
	second, mail := own(t, s, 2, telegramID(2)), own(t, s, 3, googleID("g2"))
	own(t, s, 4, telegramID(3))
	enter(t, s, p, "", closedRules)
	told(t, s, AsterfieldEvent{Kind: AsterfieldIdentities, Person: AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}, GoogleSubs: []string{}, Version: 6}}, closedRules)
	if err := s.CreateSession(context.Background(), Session{Hash: [32]byte{5}, AccountID: second.ID, Via: KindTelegram, Created: at.Add(time.Minute), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	had := AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1, 2}, GoogleSubs: []string{"g", "g2"}}
	told(t, s, AsterfieldEvent{Kind: AsterfieldSignOut, Person: had, At: at.Add(time.Second)}, closedRules)
	for n, want := range map[byte]string{1: "", 2: "", 3: "", 5: second.ID} {
		if got := sees(t, s, n); got != want {
			t.Errorf("browser %d is in %q, want %q (%s)", n, got, want, mail.ID)
		}
	}
	if sees(t, s, 4) == "" {
		t.Error("somebody else is out")
	}
}

// What Asterfield said before does not undo what it said since, whichever maply
// hears last, in an event or from a sign-in that was on its way.
func TestAsterfieldOlderNewsComesLast(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	threePeople(t, s)
	was := AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}, GoogleSubs: []string{"g"}, Version: 2}
	is := AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1}, GoogleSubs: []string{}, Version: 3}
	a, _ := enter(t, s, was, "", closedRules)
	same := func(name string) {
		t.Helper()
		got, ok, err := s.AccountByID(ctx, a.ID)
		if err != nil || !ok || got.GoogleSub != "" || got.TelegramUserID != 1 {
			t.Errorf("%s: %+v %v %v", name, got, ok, err)
		}
	}
	told(t, s, AsterfieldEvent{Kind: AsterfieldIdentities, Person: is}, closedRules)
	same("the Google is gone")
	told(t, s, AsterfieldEvent{Kind: AsterfieldIdentities, Person: was}, closedRules)
	same("older news")
	if _, _, err := s.SignInAsterfield(ctx, AsterfieldSignIn{AsterfieldPerson: was, At: at.Add(time.Hour)}, "", closedRules); !errors.Is(err, ErrSignedOut) {
		t.Errorf("an older sign-in = %v", err)
	}
	same("an older sign-in")
	// Two that became one have a newer one than both had.
	enter(t, s, AsterfieldPerson{Sub: "other", TelegramIDs: []int64{2}, Version: 9}, "", closedRules)
	told(t, s, AsterfieldEvent{Kind: AsterfieldMerged, Person: AsterfieldPerson{Sub: "s", TelegramIDs: []int64{1, 2}, GoogleSubs: []string{}, Version: 10}, From: "other"}, closedRules)
	was.Version = 9
	told(t, s, AsterfieldEvent{Kind: AsterfieldIdentities, Person: was}, closedRules)
	same("older news of one that was joined")
	was.Version = 11
	told(t, s, AsterfieldEvent{Kind: AsterfieldIdentities, Person: was}, closedRules)
	if got, _, _ := s.AccountByID(ctx, a.ID); got.GoogleSub != "g" {
		t.Errorf("newer news: %+v", got)
	}
}

// Two became one in Asterfield, a Google was removed there, and maply hears of
// the second thing first. The game of the Google is the person's, and the
// Google opens nothing, whenever the news of the merge was written.
func TestAsterfieldMergeComesLast(t *testing.T) {
	ctx := context.Background()
	is := AsterfieldPerson{Sub: "stays", TelegramIDs: []int64{1}, GoogleSubs: []string{}, Version: 6}
	before := is
	before.GoogleSubs, before.Version = []string{"g"}, 5
	for name, said := range map[string]AsterfieldPerson{"from before the Google went": before, "as it is": is} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			threePeople(t, s)
			exec(t, s, `INSERT INTO maply.site_player (id) VALUES ($1)`, guestA)
			a, _ := enter(t, s, AsterfieldPerson{Sub: "stays", TelegramIDs: []int64{1}, Version: 4}, "", closedRules)
			enter(t, s, AsterfieldPerson{Sub: "goes", GoogleSubs: []string{"g"}, Version: 1}, guestA, closedRules)
			told(t, s, AsterfieldEvent{Kind: AsterfieldIdentities, Person: is}, closedRules)
			told(t, s, AsterfieldEvent{Kind: AsterfieldMerged, Person: said, From: "goes"}, closedRules)
			got, ok, err := s.AccountByID(ctx, a.ID)
			if err != nil || !ok || got.TelegramUserID != 1 || got.GoogleSub != "" {
				t.Errorf("the account = %+v %v %v", got, ok, err)
			}
			if players, _ := s.AccountPlayers(ctx, a.ID); len(players) != 1 || countOf(t, s, `SELECT count(*) FROM maply.account`) != 1 {
				t.Errorf("players %v", players)
			}
			if n := countOf(t, s, `SELECT count(*) FROM maply.asterfield_link WHERE sub = 'stays' AND google_subs = '{}' AND version = 6`); n != 1 {
				t.Error("the link is not what Asterfield said last")
			}
			if acc, _ := enter(t, s, AsterfieldPerson{Sub: "somebody", GoogleSubs: []string{"g"}}, "", closedRules); acc.ID == a.ID {
				t.Error("the Google that was removed opens the account")
			}
		})
	}
}

// Who deletes their Asterfield account, or disconnects maply, is out here and
// keeps the game.
func TestAsterfieldIsLeft(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []AsterfieldEventKind{AsterfieldDeleted, AsterfieldDisconnected} {
		gone := AsterfieldEvent{Kind: kind, Person: AsterfieldPerson{Sub: "s"}}
		left := func(t *testing.T, p AsterfieldPerson, had ...Identity) (*Store, Account) {
			s := testStore(t)
			threePeople(t, s)
			a := own(t, s, 1, had...)
			p.Sub = "s"
			enter(t, s, p, "", closedRules)
			browserOf(t, s, 2, a.ID, ViaAsterfield, "s")
			told(t, s, gone, closedRules)
			if sees(t, s, 1) != "" || sees(t, s, 2) != "" {
				t.Fatal("somebody is still signed in")
			}
			if n := countOf(t, s, `SELECT count(*) FROM maply.asterfield_link`); n != 0 {
				t.Fatal("the sub was not forgotten")
			}
			return s, a
		}
		t.Run(string(kind)+", with a Telegram", func(t *testing.T) {
			s, a := left(t, AsterfieldPerson{TelegramIDs: []int64{1}, GoogleSubs: []string{"g", "g-2"}}, telegramID(1), googleID("g"))
			for _, g := range []string{"g", "g-2"} {
				if _, ok, _ := s.AccountOf(ctx, googleID(g)); ok {
					t.Fatalf("%s still opens the account", g)
				}
			}
			if acc, _ := enter(t, s, AsterfieldPerson{Sub: "s-new", TelegramIDs: []int64{1}, GoogleSubs: []string{"g"}}, "", closedRules); acc.ID != a.ID || acc.GoogleSub != "g" {
				t.Fatalf("back with another sub: %+v, want %s", acc, a.ID)
			}
		})
		t.Run(string(kind)+", with a Google alone", func(t *testing.T) {
			s, a := left(t, AsterfieldPerson{GoogleSubs: []string{"g"}}, googleID("g"))
			if acc, _ := enter(t, s, AsterfieldPerson{Sub: "s-new", GoogleSubs: []string{"g"}}, "", closedRules); acc.ID != a.ID {
				t.Fatalf("back with another sub: %+v, want %s", acc, a.ID)
			}
		})
		t.Run(string(kind)+", with a Google from before beside it", func(t *testing.T) {
			s, a := left(t, AsterfieldPerson{TelegramIDs: []int64{1}}, telegramID(1), googleID("g"))
			if got, _, _ := s.AccountByID(ctx, a.ID); got.GoogleSub != "g" {
				t.Fatalf("a Google Asterfield never had went: %+v", got)
			}
		})
		// They are back before maply hears that they left. For a while it
		// takes them for somebody else.
		t.Run(string(kind)+", and heard of late", func(t *testing.T) {
			s := testStore(t)
			threePeople(t, s)
			exec(t, s, `INSERT INTO maply.site_player (id) VALUES ($1)`, guestA)
			a, _ := enter(t, s, AsterfieldPerson{Sub: "s", GoogleSubs: []string{"g"}}, guestA, closedRules)
			acc, _ := enter(t, s, AsterfieldPerson{Sub: "s-new", TelegramIDs: []int64{1}, GoogleSubs: []string{"g"}}, "", closedRules)
			if acc.ID == a.ID {
				t.Fatal("a Google of somebody else's opened the account")
			}
			told(t, s, gone, closedRules)
			if players, _ := s.AccountPlayers(ctx, acc.ID); !slices.Equal(players, []string{guestA}) {
				t.Fatalf("the game they had is lost: %v", players)
			}
			if n := countOf(t, s, `SELECT count(*) FROM maply.account`); n != 1 {
				t.Fatalf("%d accounts", n)
			}
		})
	}
}

// Two people of Asterfield in one account: each by a way of their own, and
// out with it.
func TestAsterfieldStrangersInAnAccount(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, his AsterfieldPerson) (*Store, Account) {
		s := testStore(t)
		threePeople(t, s)
		a := own(t, s, 1, telegramID(1), googleID("g-his"))
		his.Sub = "his"
		enter(t, s, AsterfieldPerson{Sub: "hers", TelegramIDs: []int64{1}}, "", closedRules)
		enter(t, s, his, "", closedRules)
		browserOf(t, s, 2, a.ID, ViaAsterfield, "hers")
		browserOf(t, s, 3, a.ID, ViaAsterfield, "his")
		if sees(t, s, 3) != a.ID {
			t.Fatal("not in one account")
		}
		return s, a
	}
	his := AsterfieldPerson{TelegramIDs: []int64{2}, GoogleSubs: []string{"g-his"}}

	t.Run("she unlinks his Google", func(t *testing.T) {
		s, a := setup(t, his)
		for _, c := range []struct {
			kind, sub string
			want      bool
		}{{KindGoogle, "hers", false}, {KindGoogle, "", false}, {KindGoogle, "his", true}, {KindTelegram, "hers", true}, {KindTelegram, "his", true}, {KindTelegram, "", true}} {
			if has, err := s.AsterfieldHas(ctx, a.ID, c.kind, c.sub); err != nil || has != c.want {
				t.Errorf("%s for %q is in Asterfield = %v %v, want %v", c.kind, c.sub, has, err, c.want)
			}
		}
		if err := s.Unlink(ctx, a.ID, KindGoogle); err != nil {
			t.Fatal(err)
		}
		if sees(t, s, 3) != "" || sees(t, s, 2) != a.ID || sees(t, s, 1) != a.ID {
			t.Fatalf("the browsers see %q %q %q", sees(t, s, 1), sees(t, s, 2), sees(t, s, 3))
		}
		if acc, _ := enter(t, s, AsterfieldPerson{Sub: "his", TelegramIDs: []int64{2}, GoogleSubs: []string{"g-his"}}, "", closedRules); acc.ID == a.ID {
			t.Fatal("he is back in her account")
		}
	})
	t.Run("he has the Google no more", func(t *testing.T) {
		s, a := setup(t, his)
		told(t, s, AsterfieldEvent{Kind: AsterfieldIdentities, Person: AsterfieldPerson{Sub: "his", TelegramIDs: []int64{2}, GoogleSubs: []string{}}}, closedRules)
		if b, _, _ := s.AccountOf(ctx, telegramID(2)); b.ID == "" || b.ID == a.ID || sees(t, s, 3) != b.ID {
			t.Fatalf("he is at %+v, his browser at %q", b, sees(t, s, 3))
		}
		if sees(t, s, 2) != a.ID {
			t.Fatal("she is out")
		}
	})
	t.Run("he has another Google", func(t *testing.T) {
		s, a := setup(t, his)
		told(t, s, AsterfieldEvent{Kind: AsterfieldIdentities, Person: AsterfieldPerson{Sub: "his", TelegramIDs: []int64{2}, GoogleSubs: []string{"g-his-2"}}}, closedRules)
		// He is there as before, in the open: she can unlink this one too.
		if got, _, _ := s.AccountByID(ctx, a.ID); got.GoogleSub != "g-his-2" || sees(t, s, 3) != a.ID {
			t.Fatalf("= %+v, his browser at %q", got, sees(t, s, 3))
		}
	})
	t.Run("a third one has the Google", func(t *testing.T) {
		s, a := setup(t, his)
		c, _ := enter(t, s, AsterfieldPerson{Sub: "third", GoogleSubs: []string{"g-his"}}, "", closedRules)
		if c.ID == a.ID || sees(t, s, 3) != "" || sees(t, s, 2) != a.ID {
			t.Fatalf("the third is at %q, his browser at %q, hers at %q", c.ID, sees(t, s, 3), sees(t, s, 2))
		}
	})
}

func TestAsterfieldAccountsMerged(t *testing.T) {
	ctx := context.Background()
	merged := func(stays, goes AsterfieldPerson) AsterfieldEvent {
		return AsterfieldEvent{Kind: AsterfieldMerged, From: "goes", Person: AsterfieldPerson{Sub: "stays", TelegramIDs: append(slices.Clone(stays.TelegramIDs), goes.TelegramIDs...),
			GoogleSubs: append(slices.Clone(stays.GoogleSubs), goes.GoogleSubs...)}}
	}
	for _, c := range []struct {
		name        string
		stays, goes AsterfieldPerson
		apart       bool
	}{
		{"Google into Telegram", AsterfieldPerson{TelegramIDs: []int64{1}}, AsterfieldPerson{GoogleSubs: []string{"g"}}, false},
		{"Telegram into Google", AsterfieldPerson{GoogleSubs: []string{"g"}}, AsterfieldPerson{TelegramIDs: []int64{1}}, false},
		{"Google into Google", AsterfieldPerson{GoogleSubs: []string{"g"}}, AsterfieldPerson{GoogleSubs: []string{"g-2"}}, false},
		{"Telegram into Telegram", AsterfieldPerson{TelegramIDs: []int64{1}}, AsterfieldPerson{TelegramIDs: []int64{2}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := testStore(t)
			threePeople(t, s)
			c.stays.Sub, c.goes.Sub = "stays", "goes"
			exec(t, s, `INSERT INTO maply.site_player (id) VALUES ($1), ($2)`, guestA, guestB)
			a, _ := enter(t, s, c.stays, guestA, closedRules)
			b, _ := enter(t, s, c.goes, guestB, closedRules)
			browserOf(t, s, 1, a.ID, ViaAsterfield, "stays")
			browserOf(t, s, 2, b.ID, ViaAsterfield, "goes")
			told(t, s, merged(c.stays, c.goes), closedRules)

			now, _ := enter(t, s, AsterfieldPerson{Sub: "stays", TelegramIDs: append(slices.Clone(c.stays.TelegramIDs), c.goes.TelegramIDs...),
				GoogleSubs: append(slices.Clone(c.stays.GoogleSubs), c.goes.GoogleSubs...)}, "", closedRules)
			if sees(t, s, 1) != now.ID || sees(t, s, 2) != "" {
				t.Fatalf("the browsers see %q and %q, want %q and nothing", sees(t, s, 1), sees(t, s, 2), now.ID)
			}
			if all, stays := countOf(t, s, `SELECT count(*) FROM maply.asterfield_link`), countOf(t, s, `SELECT count(*) FROM maply.asterfield_link WHERE sub = 'stays'`); all != 1 || stays != 1 {
				t.Fatalf("%d subs, %d of them the one that stays", all, stays)
			}
			players, _ := s.AccountPlayers(ctx, now.ID)
			_, bThere, _ := s.AccountByID(ctx, b.ID)
			switch {
			case c.apart && (now.ID != a.ID || !bThere || len(players) != 1):
				t.Fatalf("two players became one: %+v, players %v", now, players)
			case !c.apart && (countOf(t, s, `SELECT count(*) FROM maply.account`) != 1 || len(players) != 2):
				t.Fatalf("not one account: %+v, players %v", now, players)
			}
		})
	}
	t.Run("only the one that goes was here", func(t *testing.T) {
		s := testStore(t)
		b, _ := enter(t, s, AsterfieldPerson{Sub: "goes", GoogleSubs: []string{"g"}}, "", closedRules)
		browserOf(t, s, 2, b.ID, ViaAsterfield, "goes")
		told(t, s, merged(AsterfieldPerson{}, AsterfieldPerson{GoogleSubs: []string{"g"}}), closedRules)
		if acc, _ := enter(t, s, AsterfieldPerson{Sub: "stays", GoogleSubs: []string{"g"}}, "", closedRules); acc.ID != b.ID || sees(t, s, 2) != "" {
			t.Fatalf("= %+v", acc)
		}
	})
	t.Run("neither was here", func(t *testing.T) {
		s := testStore(t)
		told(t, s, merged(AsterfieldPerson{}, AsterfieldPerson{GoogleSubs: []string{"g"}}), closedRules)
		if n := countOf(t, s, `SELECT count(*) FROM maply.asterfield_link`); n != 0 {
			t.Fatalf("%d subs", n)
		}
	})
}

// Joining two Asterfield accounts signs the person out of both, and maply
// hears of it in any order: nobody who was in the other account is in the
// joined one.
func TestAMergeSignsOutInAnyOrder(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name        string
		stays, goes AsterfieldPerson
	}{
		{"Google into Telegram", AsterfieldPerson{TelegramIDs: []int64{1}}, AsterfieldPerson{GoogleSubs: []string{"g"}}},
		{"Telegram into Google", AsterfieldPerson{GoogleSubs: []string{"g"}}, AsterfieldPerson{TelegramIDs: []int64{1}}},
		{"Telegram into Telegram", AsterfieldPerson{TelegramIDs: []int64{1}}, AsterfieldPerson{TelegramIDs: []int64{2}}},
	} {
		now := AsterfieldPerson{Sub: "stays", TelegramIDs: append(slices.Clone(c.stays.TelegramIDs), c.goes.TelegramIDs...),
			GoogleSubs: append([]string{}, append(slices.Clone(c.stays.GoogleSubs), c.goes.GoogleSubs...)...)}
		events := map[string]AsterfieldEvent{
			"merged":     {Kind: AsterfieldMerged, Person: now, From: "goes"},
			"logout":     {Kind: AsterfieldSignOut, Person: AsterfieldPerson{Sub: "stays"}},
			"identities": {Kind: AsterfieldIdentities, Person: now},
		}
		for _, order := range [][]string{
			{"merged", "logout", "identities"}, {"merged", "identities", "logout"}, {"logout", "merged", "identities"},
			{"logout", "identities", "merged"}, {"identities", "merged", "logout"}, {"identities", "logout", "merged"},
		} {
			t.Run(c.name+": "+strings.Join(order, ", "), func(t *testing.T) {
				s := testStore(t)
				threePeople(t, s)
				c.stays.Sub, c.goes.Sub = "stays", "goes"
				a, _ := enter(t, s, c.stays, "", closedRules)
				b, _ := enter(t, s, c.goes, "", closedRules)
				browserOf(t, s, 1, a.ID, ViaAsterfield, "stays")
				browserOf(t, s, 2, b.ID, ViaAsterfield, "goes")
				// From before the Asterfield account.
				browserOf(t, s, 3, a.ID, KindTelegram, "")
				browserOf(t, s, 4, b.ID, KindTelegram, "")
				for _, e := range order {
					told(t, s, events[e], closedRules)
					// The word of the last sign-out is not kept for as long as
					// an event may take.
					exec(t, s, `DELETE FROM maply.asterfield_out`)
					if e == "merged" && (sees(t, s, 2) != "" || sees(t, s, 4) != "") {
						t.Error("the merge left a browser of the other account in")
					}
				}
				for n := range byte(4) {
					if in := sees(t, s, n+1); in != "" {
						t.Errorf("browser %d is in %q after it all", n+1, in)
					}
				}
				// The one that asked signs in anew, and it is one person.
				acc, _ := enter(t, s, now, "", closedRules)
				if err := s.CreateSession(ctx, Session{Hash: [32]byte{5}, AccountID: acc.ID, Via: ViaAsterfield, AsterfieldSub: "stays", Created: at.Add(time.Hour), Expires: time.Now().Add(time.Hour)}); err != nil || sees(t, s, 5) != acc.ID {
					t.Errorf("signed in anew = %v, at %q", err, sees(t, s, 5))
				}
				// maply is told of the number that is gone too, maybe last.
				told(t, s, AsterfieldEvent{Kind: AsterfieldSignOut, Person: AsterfieldPerson{Sub: "goes"}}, closedRules)
				if sees(t, s, 5) != acc.ID {
					t.Error("the sign-out of before ended what came after it")
				}
			})
		}
	}
	// The other Asterfield account never was in maply, but its Google is from
	// before, with a browser.
	for _, order := range [][]string{{"logout", "identities"}, {"identities", "logout"}} {
		t.Run("a Google from before: "+strings.Join(order, ", "), func(t *testing.T) {
			s := testStore(t)
			threePeople(t, s)
			a, _ := enter(t, s, AsterfieldPerson{Sub: "stays", TelegramIDs: []int64{1}}, "", closedRules)
			b := own(t, s, 0, googleID("g"))
			browserOf(t, s, 4, b.ID, KindGoogle, "")
			for _, e := range order {
				told(t, s, map[string]AsterfieldEvent{
					"logout":     {Kind: AsterfieldSignOut, Person: AsterfieldPerson{Sub: "stays"}},
					"identities": {Kind: AsterfieldIdentities, Person: AsterfieldPerson{Sub: "stays", TelegramIDs: []int64{1}, GoogleSubs: []string{"g"}}},
				}[e], closedRules)
				// Nor does it take an event within the hour.
				exec(t, s, `UPDATE maply.asterfield_out SET received_at = now() - interval '7 days'`)
				if err := s.DeleteExpired(ctx, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if in := sees(t, s, 4); in != "" || countOf(t, s, `SELECT count(*) FROM maply.account`) != 1 {
				t.Errorf("the browser of the Google is in %q, and hers is %q", in, a.ID)
			}
		})
	}
	t.Run("a sign-in of the other one on its way", func(t *testing.T) {
		s := testStore(t)
		enter(t, s, AsterfieldPerson{Sub: "goes", GoogleSubs: []string{"g"}}, "", closedRules)
		told(t, s, AsterfieldEvent{Kind: AsterfieldMerged, Person: AsterfieldPerson{Sub: "stays", GoogleSubs: []string{"g"}}, From: "goes"}, closedRules)
		_, _, err := s.SignInAsterfield(ctx, AsterfieldSignIn{AsterfieldPerson: AsterfieldPerson{Sub: "goes", GoogleSubs: []string{"g"}}, At: at}, "", closedRules)
		if !errors.Is(err, ErrSignedOut) {
			t.Fatalf("= %v", err)
		}
	})
}

// Many browsers of two people at once make one account each, with maply's own
// sign-in among them.
func TestAsterfieldSignInsAtOnce(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	threePeople(t, s)
	own(t, s, 1, googleID("g-1"))
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			var err error
			switch i % 3 {
			case 0:
				_, _, err = s.SignInAsterfield(ctx, AsterfieldSignIn{AsterfieldPerson: AsterfieldPerson{Sub: "s-1", TelegramIDs: []int64{1}, GoogleSubs: []string{"g-1"}}, At: at}, "", closedRules)
			case 1:
				// Another person of Asterfield, with nothing of the first.
				_, _, err = s.SignInAsterfield(ctx, AsterfieldSignIn{AsterfieldPerson: AsterfieldPerson{Sub: "s-2", TelegramIDs: []int64{2}}, At: at}, "", closedRules)
			default:
				_, _, err = s.SignIn(ctx, telegramID(1), "", closedRules)
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	acc, _ := enter(t, s, AsterfieldPerson{Sub: "s-1", TelegramIDs: []int64{1}, GoogleSubs: []string{"g-1"}}, "", closedRules)
	if n := countOf(t, s, `SELECT count(*) FROM maply.account`); n != 2 || acc.TelegramUserID != 1 || acc.GoogleSub != "g-1" {
		t.Fatalf("%d accounts, %+v", n, acc)
	}
}

// The day of the deploy the schema is this one and the program may still be,
// or be again, the one before: its sessions go in as they did.
func TestTheSchemaTakesTheVersionBefore(t *testing.T) {
	s := testStore(t)
	threePeople(t, s)
	a := own(t, s, 1, telegramID(1))
	exec(t, s, `INSERT INTO maply.session (token_hash, account_id, via, created_at, expires_at) VALUES ($1, $2, 'google', now(), now() + interval '1 hour')`,
		append([]byte{7}, make([]byte, 31)...), a.ID)
	if sees(t, s, 7) != a.ID {
		t.Fatal("a session written the old way does not open its account")
	}
	rejects(t, s, checkViolation, `INSERT INTO maply.session (token_hash, account_id, via, expires_at) VALUES (decode(repeat('08', 32), 'hex'), $1, 'other', now())`, a.ID)
}
