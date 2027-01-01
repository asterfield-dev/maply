// SPDX-License-Identifier: Apache-2.0
package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/asterfield-dev/maply/internal/db"
	"github.com/asterfield-dev/maply/internal/oidc"
)

// Sign-in through the Asterfield account, the one account of everything of
// Asterfield (docs/sign-in.md). With it the site has one button, and what a
// person signs in with is connected and removed there and not here. maply
// keeps its own accounts, sessions and players: with Asterfield away nobody
// signs in anew, and everybody signed in plays on. Without the setting
// nothing of this is there.

// The names of Asterfield's events. They are names and no addresses, and
// stay as they are when its domain changes.
const (
	EventSignOut    = "http://schemas.openid.net/event/backchannel-logout"
	EventIdentities = "https://asterfield.dev/events/identities-changed"
	EventMerged     = "https://asterfield.dev/events/account-merged"
	EventDeleted    = "https://asterfield.dev/events/account-deleted"
)

const (
	// OutCookie marks a browser that signed out here. The Asterfield account
	// may still be signed in in it, and would let the next person at a shared
	// computer straight in: after a sign-out it is told to ask again.
	OutCookie = "__Host-maply_out"
	// HintCookie is the ID token the browser's session began with. The
	// Asterfield account signs a browser out for a service that shows it one
	// of that browser. It stays in the browser, with the name in it, and goes
	// nowhere but to the two addresses of a sign-out, so it cannot have the
	// prefix of the others.
	HintCookie = "__Secure-maply_hint"
	hintPath   = "/auth/logout"
	// maxHint is what a browser takes in a cookie, its name and the rest of
	// the line counted.
	maxHint = 3800
	// codeMoved is a request about sign-ins that live in the Asterfield
	// account now, from a page opened before.
	codeMoved = "moved"
)

// AsterfieldProvider is the Asterfield account; *oidc.Provider is one.
type AsterfieldProvider interface {
	Provider
	VerifyEvent(ctx context.Context, raw string) (*oidc.Event, error)
	EndSessionURL(ctx context.Context, hint, back string) (string, error)
	Ready(ctx context.Context) error
}

// Asterfield is the Asterfield account's sign-in for the site at appURL. It
// brings the number of the person for maply, their Telegrams and the numbers
// of their Googles, which find the account they had here before.
func Asterfield(issuer, appURL, clientID, secret string) *oidc.Provider {
	return oidc.New(oidc.Config{
		Issuer: issuer, ClientID: clientID, ClientSecret: secret,
		RedirectURL: CallbackURL(appURL, db.ViaAsterfield), Scopes: []string{"openid", "telegram", "google"},
	})
}

// SetAsterfield makes the Asterfield account at issuer the way in, before the
// service serves anything.
func (s *Service) SetAsterfield(p AsterfieldProvider, issuer string) {
	s.cfg.Asterfield, s.cfg.AsterfieldIssuer = p, issuer
}

// accountPage is where the person's ways to sign in are: the Asterfield
// account's page, empty when maply signs people in by itself.
func (s *Service) accountPage() string {
	if s.cfg.Asterfield == nil {
		return ""
	}
	return strings.TrimRight(s.cfg.AsterfieldIssuer, "/") + "/account"
}

// asterfieldClaims are the claims maply reads. No mail address and no phone
// number is among them; Asterfield has none to give.
type asterfieldClaims struct {
	TelegramID  int64    `json:"telegram_id"`
	TelegramIDs []int64  `json:"telegram_ids"`
	Name        string   `json:"telegram_name"`
	Username    string   `json:"telegram_username"`
	Language    string   `json:"telegram_language"`
	GoogleSubs  []string `json:"google_sub"`
	Version     int64    `json:"identities_version"`
}

// telegrams are the person's Telegrams, the main one first.
func (c asterfieldClaims) telegrams() []int64 {
	var out []int64
	if c.TelegramID != 0 {
		out = append(out, c.TelegramID)
	}
	for _, id := range c.TelegramIDs {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// asterfieldPerson is who a verified token names. Their main Telegram is put
// in core first, as with Telegram's own sign-in, and without a chat: nobody
// gets the morning post for signing in.
func (s *Service) asterfieldPerson(ctx context.Context, tok *oidc.Token) (db.AsterfieldPerson, error) {
	var c asterfieldClaims
	if err := tok.Claims(&c); err != nil {
		return db.AsterfieldPerson{}, errors.New("unreadable claims")
	}
	p := db.AsterfieldPerson{Sub: tok.Subject, TelegramIDs: c.telegrams(), GoogleSubs: c.GoogleSubs, Version: c.Version}
	if p.GoogleSubs == nil {
		// maply asked for them: none were named because there are none.
		p.GoogleSubs = []string{}
	}
	if len(p.TelegramIDs) == 0 {
		return p, nil
	}
	return p, s.touchTelegram(ctx, telegramClaims{
		ID: json.RawMessage(itoa(p.TelegramIDs[0])), Name: c.Name, PreferredUsername: c.Username, Locale: c.Language,
	})
}

func (s *Service) finishAsterfield(w http.ResponseWriter, r *http.Request, f flow, tok *oidc.Token) {
	ctx := r.Context()
	p, err := s.asterfieldPerson(ctx, tok)
	if err != nil {
		s.result(w, r, f, codeFailed, err)
		return
	}
	guest := GuestID(r)
	acc, res, err := s.cfg.Store.SignInAsterfield(ctx, db.AsterfieldSignIn{
		AsterfieldPerson: p, SID: tok.SID, At: tok.At, Silent: f.silent(), Since: tok.Since,
	}, guest, s.rules())
	if errors.Is(err, db.ErrStaysOut) {
		// This browser is out as the one they pressed "everywhere" in, and is
		// told so now: it was not there then.
		s.markOut(w)
		s.result(w, r, f, codeExpired, err)
		return
	}
	if errors.Is(err, db.ErrSignedOut) {
		// They signed out of everything while this was on its way.
		s.result(w, r, f, codeExpired, err)
		return
	}
	if err != nil {
		s.result(w, r, f, codeFailed, err)
		return
	}
	// The sign-in may have moved browsers between accounts.
	s.forgetAll()
	code := codeOK
	if res.Merged {
		code = codeMerged
	}
	setHint(w, tok.Raw)
	s.signedIn(w, r, f, db.Session{AccountID: acc.ID, Via: db.ViaAsterfield, AsterfieldSub: p.Sub, AsterfieldSID: tok.SID, Created: tok.At},
		res.Created, guest, code)
}

func setHint(w http.ResponseWriter, token string) {
	c := &http.Cookie{Name: HintCookie, Value: token, Path: hintPath, MaxAge: int(SessionLife.Seconds()), HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode}
	if token == "" || len(token) > maxHint {
		c.Value, c.MaxAge = "", -1
	}
	http.SetCookie(w, c)
}

// signedOut answers a sign-out that is done. A browser that came through the
// Asterfield account is signed in there too, and the next person at it would
// be let in without a question: `to` is where the page sends it, to be signed
// out there and come back. When the account is away, or there is nothing to
// show it, `open` is the account's page: it is still open in this browser, and
// the person is told so.
func (s *Service) signedOut(w http.ResponseWriter, r *http.Request) {
	out := struct {
		OK   bool   `json:"ok"`
		To   string `json:"to,omitempty"`
		Open string `json:"open,omitempty"`
	}{OK: true}
	hint, err := r.Cookie(HintCookie)
	if s.cfg.Asterfield != nil && (err == nil || s.viewerOf(r).Via == db.ViaAsterfield) {
		out.Open = s.accountPage()
		if err == nil {
			to, err := s.cfg.Asterfield.EndSessionURL(r.Context(), hint.Value, strings.TrimRight(s.cfg.AppURL, "/"))
			if err == nil {
				out.To, out.Open = to, ""
			} else {
				s.log.Warn("sign out", "result", codeUnavailable, "error", errClass(err))
			}
		}
	}
	clearCookie(w, SessionCookie)
	setHint(w, "")
	s.markOut(w)
	writeJSON(w, http.StatusOK, out)
}

// events takes what the Asterfield account says of a person outside of a
// sign-in: a signed token, as OpenID Connect Back-Channel Logout has it. It
// is sent again until the answer is 200 or 204, so whatever is not done is
// answered with an error.
func (s *Service) events(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Asterfield == nil {
		// Taken away for a while, it does not lose what happens meanwhile:
		// they are sent for seven days.
		writeError(w, http.StatusServiceUnavailable, codeUnavailable)
		return
	}
	// What is refused is counted and nothing else, after it was looked at: a
	// good one is taken whatever came before it from the same network.
	refuse := func() {
		if !s.badEvents.allow(clientIP(r)) {
			writeError(w, http.StatusTooManyRequests, codeRateLimited)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request")
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil || r.PostForm.Get("logout_token") == "" {
		refuse()
		return
	}
	ctx := r.Context()
	got, err := s.cfg.Asterfield.VerifyEvent(ctx, r.PostForm.Get("logout_token"))
	if err != nil {
		s.log.Warn("asterfield event", "result", "refused", "error", errClass(err))
		var oe *oidc.Error
		if errors.As(err, &oe) && oe.Code == oidc.CodeUnavailable {
			writeError(w, http.StatusServiceUnavailable, codeUnavailable)
			return
		}
		refuse()
		return
	}
	ev, err := asterfieldEvent(got)
	if err != nil {
		s.log.Warn("asterfield event", "result", "refused", "error", err)
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if ev.Kind == "" {
		// One maply has no use for. Asterfield need not send it for a week.
		s.log.Warn("asterfield event", "result", "unknown")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.sweep(ctx)
	fresh, err := s.cfg.Store.ApplyAsterfield(ctx, ev, s.rules())
	if err != nil {
		s.log.Error("asterfield event", "event", string(ev.Kind), "error", errClass(err))
		writeError(w, http.StatusServiceUnavailable, codeUnavailable)
		return
	}
	s.forgetAll()
	s.log.Info("asterfield event", "event", string(ev.Kind), "result", codeOK, "fresh", fresh)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// asterfieldEvent reads a verified event; its Kind is empty for one maply
// does not know.
func asterfieldEvent(got *oidc.Event) (db.AsterfieldEvent, error) {
	ev := db.AsterfieldEvent{ID: got.ID, SID: got.SID, At: got.At, Person: db.AsterfieldPerson{Sub: got.Subject}}
	bad := errors.New("an event with an unreadable body")
	switch got.Type {
	case EventSignOut:
		// maply was disconnected there, which ends more than the sessions.
		var b struct {
			asterfieldClaims
			Disconnected bool `json:"disconnected"`
		}
		if json.Unmarshal(got.Body, &b) != nil {
			return ev, bad
		}
		if got.SID == "" {
			ev.Person.TelegramIDs, ev.Person.GoogleSubs = b.telegrams(), b.GoogleSubs
		}
		ev.Kind = db.AsterfieldSignOut
		if b.Disconnected {
			ev.Kind = db.AsterfieldDisconnected
		}
	case EventDeleted:
		ev.Kind = db.AsterfieldDeleted
	case EventMerged:
		var b struct {
			asterfieldClaims
			From string `json:"from"`
		}
		if json.Unmarshal(got.Body, &b) != nil || b.From == "" || len(b.From) > 255 {
			return ev, bad
		}
		ev.Kind, ev.From = db.AsterfieldMerged, b.From
		ev.Person.TelegramIDs, ev.Person.GoogleSubs, ev.Person.Version = b.telegrams(), b.GoogleSubs, b.Version
	case EventIdentities:
		// Without telegram_id there is no Telegram. google_sub that is not
		// there says nothing: what was told at the last sign-in holds.
		var c asterfieldClaims
		if json.Unmarshal(got.Body, &c) != nil {
			return ev, bad
		}
		ev.Kind = db.AsterfieldIdentities
		ev.Person.TelegramIDs, ev.Person.GoogleSubs, ev.Person.Version = c.telegrams(), c.GoogleSubs, c.Version
	}
	return ev, nil
}

// withPrompt adds to an address of the Asterfield account what it may ask:
// "login" for a sign-in anew, whoever is signed in there, "none" for nothing.
func withPrompt(to, prompt string) string {
	u, err := url.Parse(to)
	if err != nil {
		return to
	}
	q := u.Query()
	q.Set("prompt", prompt)
	u.RawQuery = q.Encode()
	return u.String()
}

// markOut remembers a sign-out in the browser, for the next sign-in.
func (s *Service) markOut(w http.ResponseWriter) {
	if s.cfg.Asterfield == nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: OutCookie, Value: "1", Path: "/", MaxAge: int(SessionLife.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
}
