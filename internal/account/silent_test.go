// SPDX-License-Identifier: Apache-2.0
package account

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asterfield-dev/tg"

	"github.com/asterfield-dev/maply/internal/db"
	"github.com/asterfield-dev/maply/internal/oidc/oidctest"
)

// memory is a store with one account and its sessions; what it has no answer
// for is a nil dereference, which fails the test.
type memory struct {
	Store
	mu       sync.Mutex
	sessions map[[32]byte]db.Session
	putOut   map[[32]byte]bool
	out      time.Time
	away     bool
	unsure   bool
	guests   []string
}

const (
	memoryAccount = "00000000-0000-4000-8000-000000000001"
	guestID       = "6f1c2a7e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
)

var errAway = errors.New("the database is away")

func (m *memory) LookupSession(_ context.Context, h [32]byte, _ time.Time) (db.SessionAccount, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.away {
		return db.SessionAccount{}, false, errAway
	}
	x, ok := m.sessions[h]
	return db.SessionAccount{Session: x, Account: db.Account{ID: memoryAccount, GoogleSub: "g"}}, ok, nil
}

func (m *memory) SignInAsterfield(_ context.Context, in db.AsterfieldSignIn, guest string, _ db.Rules) (db.Account, db.AsterfieldResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if in.Silent && !m.out.IsZero() && !m.out.Before(in.Since) {
		return db.Account{}, db.AsterfieldResult{}, db.ErrStaysOut
	}
	m.guests = append(m.guests, guest)
	return db.Account{ID: memoryAccount}, db.AsterfieldResult{}, nil
}

func (m *memory) CreateSession(_ context.Context, x db.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[x.Hash] = x
	return nil
}

func (m *memory) DeleteSession(_ context.Context, h [32]byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, h)
	return nil
}

func (m *memory) SignOutEverywhere(_ context.Context, _ string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.end()
	m.out = at
	return nil
}

func (m *memory) DeleteAccount(context.Context, string, string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.end()
	m.out = time.Time{}
	return nil
}

func (m *memory) end() {
	for h := range m.sessions {
		m.putOut[h] = true
	}
	clear(m.sessions)
}

func (m *memory) PutOut(_ context.Context, h [32]byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unsure {
		return false, errAway
	}
	return m.putOut[h], nil
}

func (m *memory) AccountView(_ context.Context, id string) (db.AccountView, bool, error) {
	return db.AccountView{Account: db.Account{ID: id, GoogleSub: "g"}}, true, nil
}

func (m *memory) PlayerOwned(context.Context, string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.away {
		return false, errAway
	}
	return false, nil
}

func (m *memory) GuestOf(context.Context, string) (int, bool, error) { return 3, true, nil }
func (m *memory) DeleteExpired(context.Context, time.Time) error     { return nil }
func (m *memory) TouchPerson(context.Context, tg.User) error         { return nil }
func (m *memory) PersonKnown(context.Context, int64) (bool, error)   { return true, nil }
func (m *memory) AsterfieldHas(context.Context, string, string, string) (bool, error) {
	return true, nil
}

// quiet is the service with the Asterfield account as its way in, and browsers
// that open it.
type quiet struct {
	t     *testing.T
	svc   *Service
	srv   *httptest.Server
	fake  *oidctest.Provider
	store *memory
	ahead atomic.Int64
}

var oksana = oidctest.Identity{Sub: "ast-oksana", Googles: []string{"g-oksana"}}

// here is an address whose path and query have to come back as they are.
const here = "/play?c=K7%20QF&flag&b=2&a=1"

func newQuiet(t *testing.T) *quiet {
	q := &quiet{t: t, store: &memory{sessions: map[[32]byte]db.Session{}, putOut: map[[32]byte]bool{}}}
	q.fake = oidctest.Start(t, "maply", "secret", false)
	q.fake.Asterfield = true
	q.fake.SetPeople([]oidctest.Identity{oksana})
	q.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { q.svc.Middleware(q.svc.Handler()).ServeHTTP(w, r) }))
	t.Cleanup(q.srv.Close)
	q.svc = New(Config{Store: q.store, Key: []byte("k"), AppURL: q.srv.URL,
		Now: func() time.Time { return time.Now().Add(time.Duration(q.ahead.Load())) }})
	q.svc.SetAsterfield(Asterfield(q.fake.Issuer, q.srv.URL, "maply", "secret"), q.fake.Issuer)
	return q
}

type visitor struct {
	*http.Client
	q *quiet
}

// visitor is a browser; there, when somebody is signed in to Asterfield in it.
func (q *quiet) visitor(there bool) *visitor {
	c := *q.srv.Client()
	c.Jar, _ = cookiejar.New(nil)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	v := &visitor{&c, q}
	if there {
		v.signInThere(time.Now())
	}
	return v
}

// signInThere is a sign-in on another site of Asterfield.
func (v *visitor) signInThere(since time.Time) {
	v.q.fake.Now = func() time.Time { return since }
	v.hop(v.q.fake.Issuer + "/account?in=0")
	v.q.fake.Now = nil
}

func (v *visitor) site() *url.URL { u, _ := url.Parse(v.q.srv.URL); return u }

func (v *visitor) set(name, value string) {
	v.Jar.SetCookies(v.site(), []*http.Cookie{{Name: name, Value: value, Path: "/", Secure: true}})
}

func (v *visitor) cookie(name string) string {
	for _, c := range v.Jar.Cookies(v.site()) {
		if strings.HasPrefix(c.Name, name) {
			return c.Value
		}
	}
	return ""
}

// hop opens one address and says where it leads, as seen from the site.
func (v *visitor) hop(to string) string {
	v.q.t.Helper()
	if strings.HasPrefix(to, "/") {
		to = v.q.srv.URL + to
	}
	resp, err := v.Get(to)
	if err != nil {
		v.q.t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode/100 != 3 {
		v.q.t.Fatalf("%s = %d and leads nowhere", to, resp.StatusCode)
	}
	return strings.TrimPrefix(resp.Header.Get("Location"), v.q.srv.URL)
}

func silentStart(at string) string {
	return "/auth/asterfield/start?silent=1&return_to=" + url.QueryEscape(at)
}

// comeBack goes the whole way from an address and says where it ends.
func (v *visitor) comeBack(from string) string {
	v.q.t.Helper()
	to := v.hop(from)
	for range 3 {
		if strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "/auth/") {
			return to
		}
		to = v.hop(to)
	}
	v.q.t.Fatalf("%s ends nowhere: %s", from, to)
	return ""
}

func (v *visitor) me() map[string]any {
	v.q.t.Helper()
	resp, err := v.Get(v.q.srv.URL + "/api/me")
	if err != nil {
		v.q.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		v.q.t.Fatal(err)
	}
	return out
}

func (v *visitor) post(path string) { v.q.t.Helper(); v.send("POST", path, "{}") }

func (v *visitor) deleteAccount() {
	v.q.t.Helper()
	v.send("DELETE", "/api/account", `{"confirm":"delete"}`)
}

func (v *visitor) send(method, path, body string) {
	v.q.t.Helper()
	req, _ := http.NewRequest(method, v.q.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := v.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		v.q.t.Fatalf("%s %s: %v %v", method, path, resp, err)
	}
	resp.Body.Close()
}

// asked says whether a page of this visitor begins with the silent sign-in.
func (v *visitor) asked() bool {
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range v.Jar.Cookies(v.site()) {
		r.AddCookie(c)
	}
	return v.q.svc.Silent(r)
}

func TestWhoIsSignedInToAsterfieldIsSignedInHere(t *testing.T) {
	q := newQuiet(t)
	v := q.visitor(true)
	v.set(GuestCookie, guestID)
	if !v.asked() {
		t.Fatal("the page does not ask for it")
	}
	if got := v.comeBack(silentStart(here)); got != here+"&auth=ok" {
		t.Fatalf("it ends at %s", got)
	}
	if got := q.fake.LastAuthRequest().Get("prompt"); got != "none" {
		t.Fatalf("prompt = %q", got)
	}
	me := v.me()
	if me["account"] == nil || v.asked() {
		t.Fatalf("me = %v, and the page asks again: %v", me, v.asked())
	}
	// The guest of this browser is treated as after a press: named to the
	// store, and asked about when the account was there already.
	if g, _ := me["guest"].(map[string]any); g == nil || g["answers"] != float64(3) || q.store.guests[0] != guestID {
		t.Fatalf("me = %v, guests %v", me, q.store.guests)
	}
	if v.cookie(SilentCookie) != "" {
		t.Fatal("the cookie of a finished sign-in is still there")
	}
	// A page from before that asks once more changes nothing.
	if got := v.hop(silentStart(here)); got != here {
		t.Fatalf("somebody signed in is sent to %s", got)
	}
}

// Each of these keeps the browser at home: it is back where it was, with
// nothing in the address, no cookie, and Asterfield never saw it.
func TestWhoStaysAtHome(t *testing.T) {
	for name, set := range map[string]func(q *quiet, v *visitor){
		"no mark":                func(_ *quiet, v *visitor) { v.Jar, _ = cookiejar.New(nil) },
		"a mark of another kind": func(_ *quiet, v *visitor) { v.set(MarkCookie, "0") },
		"signed out here":        func(_ *quiet, v *visitor) { v.set(OutCookie, "1") },
		"put out from another browser": func(q *quiet, v *visitor) {
			v.set(SessionCookie, strings.Repeat("a", 43))
			q.store.putOut[hashToken(strings.Repeat("a", 43))] = true
		},
		"nobody can say whether it was": func(q *quiet, v *visitor) {
			v.set(SessionCookie, strings.Repeat("a", 43))
			q.store.unsure = true
		},
		"Asterfield is down": func(q *quiet, _ *visitor) { q.fake.Down(true) },
		"no Asterfield":      func(q *quiet, _ *visitor) { q.svc.cfg.Asterfield = nil },
		"too many from here": func(q *quiet, v *visitor) {
			for range 60 {
				q.svc.silentLimit.allow("127.0.0.1")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQuiet(t)
			v := q.visitor(true)
			set(q, v)
			if got := v.hop(silentStart(here)); got != here {
				t.Fatalf("it is sent to %s", got)
			}
			if q.fake.LastAuthRequest() != nil || v.cookie(SilentCookie) != "" {
				t.Fatal("it began all the same")
			}
			if name != "Asterfield is down" && name != "too many from here" && v.asked() {
				t.Fatal("the page asks for it")
			}
		})
	}
}

// Who pressed the button hears that it is the account that is away, and stays
// on the site: before they leave, and when it says so itself.
func TestThePressHearsThatAsterfieldIsAway(t *testing.T) {
	const start = "/auth/asterfield/start?return_to=/days"
	q := newQuiet(t)
	v := q.visitor(false)
	for _, e := range []string{"temporarily_unavailable", "server_error"} {
		there, err := url.Parse(v.hop(start))
		if err != nil || !strings.HasPrefix(there.String(), q.fake.Issuer) {
			t.Fatalf("a press leads to %s", there)
		}
		if got := v.hop("/auth/asterfield/callback?error=" + e + "&state=" + there.Query().Get("state")); got != "/days?auth=unavailable" {
			t.Errorf("%s ends at %s", e, got)
		}
	}
	// What the account said of itself once is kept, so only asking now tells.
	q.fake.Down(true)
	q.ahead.Store(int64(time.Minute))
	if got := v.hop(start); got != "/days?auth=unavailable" {
		t.Errorf("a press with the account away leads to %s", got)
	}
	if v.cookie(FlowCookie) != "" {
		t.Error("it began all the same")
	}
}

// Whatever a silent sign-in comes back with, but a sign-in, nobody hears of it.
func TestNobodyHearsOfASilentError(t *testing.T) {
	for _, e := range []string{"login_required", "interaction_required", "temporarily_unavailable", "access_denied", "server_error", "invalid_request"} {
		q := newQuiet(t)
		v := q.visitor(true)
		q.fake.RefuseSilently(e)
		if got := v.comeBack(silentStart(here)); got != here {
			t.Errorf("%s ends at %s", e, got)
		}
		if v.cookie(SilentCookie) != "" || v.me()["account"] != nil {
			t.Errorf("%s leaves something behind", e)
		}
	}
	for name, spoil := range map[string]func(q *quiet, v *visitor, back string) string{
		"too late": func(q *quiet, _ *visitor, back string) string {
			q.ahead.Store(int64(FlowLife + time.Minute))
			return back
		},
		"another issuer": func(_ *quiet, _ *visitor, back string) string { return change(back, "iss", "https://evil.test") },
		"another code":   func(_ *quiet, _ *visitor, back string) string { return change(back, "code", "made-up") },
		"another provider": func(_ *quiet, _ *visitor, back string) string {
			return strings.Replace(back, "/asterfield/", "/google/", 1)
		},
		"a second time": func(_ *quiet, v *visitor, back string) string {
			kept := v.Jar.Cookies(v.site())
			v.hop(back)
			v.Jar, _ = cookiejar.New(nil)
			for _, c := range kept {
				v.set(c.Name, c.Value)
			}
			return back
		},
		"signed in meanwhile": func(q *quiet, v *visitor, back string) string {
			q.store.sessions[hashToken(strings.Repeat("a", 43))] = db.Session{AccountID: memoryAccount}
			v.set(SessionCookie, strings.Repeat("a", 43))
			return back
		},
		"the database is away": func(q *quiet, v *visitor, back string) string {
			v.set(GuestCookie, guestID)
			q.store.away = true
			return back
		},
		"too many from here": func(q *quiet, _ *visitor, back string) string {
			for range 60 {
				q.svc.silentLimit.allow("127.0.0.1")
			}
			return back
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQuiet(t)
			v := q.visitor(true)
			back := spoil(q, v, v.hop(v.hop(silentStart(here))))
			if got := v.hop(back); got != here {
				t.Fatalf("it ends at %s", got)
			}
		})
	}
	// The same end of a sign-in somebody asked for is told.
	q := newQuiet(t)
	v := q.visitor(false)
	q.fake.Cancel()
	if got := v.comeBack("/auth/asterfield/start?return_to=" + url.QueryEscape(here)); got != here+"&auth=cancelled" {
		t.Errorf("a cancelled sign-in ends at %s", got)
	}
}

func change(to, k, v string) string {
	path, query, _ := strings.Cut(to, "?")
	q, _ := url.ParseQuery(query)
	q.Set(k, v)
	return path + "?" + q.Encode()
}

// A page that opens in another tab does not take the place of a sign-in the
// person is in the middle of, nor of another page's.
func TestASilentSignInLeavesTheOthersAlone(t *testing.T) {
	q := newQuiet(t)
	v := q.visitor(true)
	q.fake.Disconnect(oksana.Sub)
	q.fake.SignInAs(oksana)
	asked := v.hop(v.hop("/auth/asterfield/start?return_to=/me"))
	one := v.hop(v.hop(silentStart("/days")))
	two := v.hop(v.hop(silentStart("/top")))
	if got := v.hop(two); got != "/top" {
		t.Fatalf("the second silent one ends at %s", got)
	}
	if got := v.hop(one); got != "/days" {
		t.Fatalf("the first silent one ends at %s", got)
	}
	if got := v.hop(asked); got != "/me?auth=ok" {
		t.Fatalf("the one the person asked for ends at %s", got)
	}
	// And the pages of a network do not use up its tries at the button.
	for range 100 {
		v.hop(silentStart("/"))
	}
	if got := q.visitor(false).hop("/auth/asterfield/start"); !strings.HasPrefix(got, q.fake.Issuer) {
		t.Fatalf("the button leads to %s", got)
	}
}

// After a sign-out the page does not go back in, until the person does.
func TestASignOutStays(t *testing.T) {
	for path, leave := range map[string]func(v *visitor){
		"/auth/logout":     func(v *visitor) { v.post("/auth/logout") },
		"/auth/logout/all": func(v *visitor) { v.post("/auth/logout/all") },
		"/api/account":     func(v *visitor) { v.deleteAccount() },
	} {
		q := newQuiet(t)
		v := q.visitor(true)
		v.comeBack(silentStart("/"))
		leave(v)
		// Asterfield could not be reached to end it there too: the mark stays.
		if v.cookie(MarkCookie) == "" || v.asked() || v.me()["silent"] != nil {
			t.Fatalf("%s: the page asks to be let in", path)
		}
		if got := v.hop(silentStart(here)); got != here {
			t.Fatalf("%s: it is sent to %s", path, got)
		}
		to, _ := url.Parse(v.hop("/auth/asterfield/start"))
		if to.Query().Get("prompt") != "login" {
			t.Fatalf("%s: the button leads to %s", path, to)
		}
	}
}

// "Everywhere" and a deleted account reach the other browsers too, though
// Asterfield would let them in, and make the person a new account. The button
// does as before.
func TestWhoIsPutOutWaitsForTheButton(t *testing.T) {
	for name, leave := range map[string]func(q *quiet, phone *visitor){
		"everywhere": func(_ *quiet, phone *visitor) { phone.post("/auth/logout/all") },
		"deleted":    func(_ *quiet, phone *visitor) { phone.deleteAccount() },
		// What is known of the first goes with the account.
		"everywhere, then deleted": func(q *quiet, phone *visitor) {
			phone.post("/auth/logout/all")
			q.fake.SignInAs(oksana)
			phone.comeBack("/auth/asterfield/start")
			phone.deleteAccount()
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQuiet(t)
			laptop, desk, phone := q.visitor(true), q.visitor(true), q.visitor(true)
			for _, v := range []*visitor{laptop, desk, phone} {
				v.comeBack(silentStart("/"))
			}
			leave(q, phone)
			signIns := len(q.store.guests)
			// The page of one hears it from /api/me, and another is on its way
			// already, from a page that heard something else.
			if me := laptop.me(); me["account"] != nil || me["silent"] != nil || laptop.asked() {
				t.Fatalf("me = %v", me)
			}
			for _, v := range []*visitor{laptop, desk} {
				if got := v.hop(silentStart(here)); got != here || v.cookie(OutCookie) == "" {
					t.Fatalf("it is sent to %s", got)
				}
			}
			if len(q.store.guests) != signIns {
				t.Fatal("somebody signed in by itself")
			}
			q.fake.SignInAs(oksana)
			if got := laptop.comeBack("/auth/asterfield/start?return_to=/me"); got != "/me?auth=ok" || laptop.me()["account"] == nil {
				t.Fatalf("the button ends at %s", got)
			}
		})
	}
}

// "Everywhere" holds also in a browser that had no session here to end: with a
// sign-in to Asterfield from before, nobody comes in by itself.
func TestASignOutEverywhereHoldsWhereNobodyWas(t *testing.T) {
	q := newQuiet(t)
	desk, phone := q.visitor(false), q.visitor(false)
	for _, v := range []*visitor{desk, phone} {
		v.signInThere(time.Now().Add(-time.Hour))
	}
	phone.comeBack(silentStart("/"))
	phone.post("/auth/logout/all")
	if got := desk.comeBack(silentStart(here)); got != here || desk.me()["account"] != nil {
		t.Fatalf("it ends at %s, signed in: %v", got, desk.me()["account"])
	}
	// It is as out as the other now, and does not even try.
	if desk.asked() || desk.cookie(OutCookie) == "" {
		t.Fatal("the page asks again")
	}
	// Signed in to Asterfield anew, they are let in, in a browser that did not
	// sign out.
	tablet := q.visitor(false)
	tablet.signInThere(time.Now().Add(time.Hour))
	if got := tablet.comeBack(silentStart("/")); got != "/?auth=ok" {
		t.Fatalf("a new sign-in there ends at %s", got)
	}
}

// A session that Asterfield ended is a page's to find out: somebody signed out
// on framy and in again is let in here too.
func TestAnEndedSessionMayComeBack(t *testing.T) {
	q := newQuiet(t)
	v := q.visitor(true)
	v.comeBack(silentStart("/"))
	clear(q.store.sessions)
	q.svc.forgetAll()
	if me := v.me(); me["silent"] != true {
		t.Fatalf("me = %v", me)
	}
	if got := v.comeBack(silentStart("/days")); got != "/days?auth=ok" || v.me()["account"] == nil {
		t.Fatalf("it ends at %s", got)
	}
	// Who was never in hears nothing of it: their page has asked already.
	if me := q.visitor(true).me(); me["silent"] != nil {
		t.Fatalf("a guest's me = %v", me)
	}
}

// However many come at once, the account is asked one time, and nobody waits
// longer than that may take.
func TestTheAccountIsAskedOnce(t *testing.T) {
	var asked atomic.Int64
	release := make(chan struct{})
	o := &once{wait: 300 * time.Millisecond, keep: 50 * time.Millisecond, now: time.Now, get: func(ctx context.Context) bool {
		asked.Add(1)
		select {
		case <-release:
			return true
		case <-ctx.Done():
			return false
		}
	}}
	many := func() (yes int64) {
		var n atomic.Int64
		var wg sync.WaitGroup
		for range 200 {
			wg.Go(func() {
				if o.ask(t.Context()) {
					n.Add(1)
				}
			})
		}
		wg.Wait()
		return n.Load()
	}
	began := time.Now()
	if yes := many(); yes != 0 || asked.Load() != 1 {
		t.Fatalf("with no answer %d were sent, after %d questions", yes, asked.Load())
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("they waited for %s", took)
	}
	if o.ask(t.Context()) || asked.Load() != 1 {
		t.Fatal("the answer was not kept")
	}
	close(release)
	time.Sleep(60 * time.Millisecond)
	if yes := many(); yes != 200 || asked.Load() > 3 {
		t.Fatalf("back again, %d were sent after %d questions", yes, asked.Load())
	}
	// Who asked first and left takes the answer from nobody.
	time.Sleep(60 * time.Millisecond)
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	o.ask(gone)
	if !o.ask(t.Context()) {
		t.Fatal("the answer went with who asked for it")
	}
}
