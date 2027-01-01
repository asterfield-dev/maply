// SPDX-License-Identifier: Apache-2.0

// Package oidctest is a stand-in for oauth.telegram.org, Google's sign-in and
// the Asterfield account, for tests and for the local stand: the discovery document, the keys, an
// authorization endpoint, and a token endpoint as strict as the real ones are
// meant to be (the client authenticates in a header, the PKCE verifier has to
// match the challenge, a code is good once and only for its redirect URI).
//
// A sign-in is approved at once as the identity SignInAs set, or, with none
// set, the authorization endpoint shows a page to pick one of People or to
// cancel, which is what the stand shows its user.
//
// As the Asterfield account it also remembers who is signed in in a browser,
// in a cookie, and says that somebody is with the mark every site reads. So it
// answers prompt=none as the real one does. Its /account is a page to sign in
// and out there, and to disconnect the service.
package oidctest

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Identity is who signs in. Telegram's tokens carry ID, Name and Username,
// with an opaque Sub that is never the account; Google's carry Sub alone.
// The Asterfield account's carry Sub, the number for maply, with ID as the
// main Telegram, OtherIDs as the rest and Googles, and SID, the browser's
// session there.
type Identity struct {
	ID       int64
	Name     string
	Username string
	Sub      string
	OtherIDs []int64
	Googles  []string
	SID      string
}

// AsterfieldClaims are the claims the Asterfield account gives maply about
// the identity (docs/design.md of the account repository).
func (id Identity) AsterfieldClaims() map[string]any {
	out := map[string]any{"sub": id.Sub}
	if id.SID != "" {
		out["sid"] = id.SID
	}
	if id.ID != 0 {
		out["telegram_id"], out["telegram_ids"] = id.ID, append([]int64{id.ID}, id.OtherIDs...)
		if id.Name != "" {
			out["telegram_name"] = id.Name
		}
		if id.Username != "" {
			out["telegram_username"] = id.Username
		}
	}
	if len(id.Googles) > 0 {
		out["google_sub"] = id.Googles
	}
	return out
}

// EventToken is an event as the provider would send it now, signed with the
// published key: events holds one name with its body. edit may change the
// claims first.
func (p *Provider) EventToken(sub, jti string, events map[string]any, edit func(claims map[string]any)) string {
	return JWT(map[string]any{"alg": "RS256", "typ": "logout+jwt", "kid": "test-key"}, p.eventClaims(sub, jti, events, edit), rsaSign(Key(), crypto.SHA256))
}

// EventTokenAs is EventToken with a type and a key of the caller's.
func (p *Provider) EventTokenAs(typ string, key *rsa.PrivateKey, sub, jti string, events map[string]any) string {
	return JWT(map[string]any{"alg": "RS256", "typ": typ, "kid": "test-key"}, p.eventClaims(sub, jti, events, nil), rsaSign(key, crypto.SHA256))
}

func (p *Provider) eventClaims(sub, jti string, events map[string]any, edit func(map[string]any)) map[string]any {
	now := p.now()
	c := map[string]any{"iss": p.Issuer, "aud": p.ClientID, "sub": sub, "jti": jti,
		"iat": now.Unix(), "toe": now.Unix(), "exp": now.Add(2 * time.Minute).Unix(), "events": events}
	if edit != nil {
		edit(c)
	}
	return c
}

const (
	// MarkCookie is the Asterfield account's word that somebody is signed in.
	MarkCookie = "asterfield"
	// hereCookie is who, by their sub, with the time they signed in.
	hereCookie = "fake_asterfield"
)

// Label is how the picking page names the identity.
func (id Identity) Label() string {
	if id.ID != 0 {
		s := id.Name
		if id.Username != "" {
			s += " (@" + id.Username + ")"
		}
		return s + " · id " + strconv.FormatInt(id.ID, 10)
	}
	if id.Name != "" {
		return id.Name + " · sub " + id.Sub
	}
	return "sub " + id.Sub
}

type code struct {
	challenge, nonce, redirect string
	who                        Identity
	since                      time.Time
	used                       bool
}

type pending struct {
	q url.Values
}

// Provider is one fake provider. Set the exported fields before it serves.
type Provider struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	// Telegram shapes the claims as Telegram does, and Asterfield as the
	// Asterfield account does.
	Telegram   bool
	Asterfield bool
	// Now is the clock of the tokens it issues.
	Now func() time.Time

	mu       sync.Mutex
	next     *Identity
	people   []Identity
	deny     bool
	down     bool
	refuse   string
	gone     map[string]bool
	codes    map[string]*code
	waiting  map[string]pending
	edit     func(map[string]any)
	sign     func(map[string]any) string
	tokens   int
	hold     chan struct{}
	held     int
	lastAuth url.Values
	lastOut  url.Values
}

// New is a provider at issuer, which has to be where its handler is served:
// a path in issuer is the prefix of every endpoint.
func New(issuer, clientID, secret string, telegram bool) *Provider {
	return &Provider{Issuer: strings.TrimRight(issuer, "/"), ClientID: clientID, ClientSecret: secret, Telegram: telegram,
		codes: map[string]*code{}, waiting: map[string]pending{}, gone: map[string]bool{}}
}

// Start serves a new provider on a test server that closes with the test.
func Start(t testing.TB, clientID, secret string, telegram bool) *Provider {
	t.Helper()
	p := New("", clientID, secret, telegram)
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	p.Issuer = srv.URL
	return p
}

// SignInAs makes every sign-in from now on approve at once as id.
func (p *Provider) SignInAs(id Identity) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next, p.deny = &id, false
}

// Cancel makes the sign-ins refuse, as a person who pressed Cancel would.
func (p *Provider) Cancel() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deny = true
}

// SetPeople is the list the picking page offers; SignInAs wins over it.
func (p *Provider) SetPeople(people []Identity) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.people = append([]Identity(nil), people...)
}

// RefuseSilently makes every prompt=none end with this error, or with "" as
// the browser's own sign-in there has it.
func (p *Provider) RefuseSilently(e string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuse = e
}

// Disconnect is a person who disconnected the service: it is not let in again
// before they say so on a page.
func (p *Provider) Disconnect(sub string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gone[sub] = true
}

// Mark is what a browser has after a sign-in there at since: the mark for
// every site, and the provider's own cookie.
func (p *Provider) Mark(who Identity, since time.Time) []*http.Cookie {
	out := []*http.Cookie{{Name: MarkCookie, Value: "1"}, {Name: hereCookie, Value: url.QueryEscape(who.Sub) + "." + strconv.FormatInt(since.Unix(), 10)}}
	for _, c := range out {
		c.Path, c.MaxAge, c.SameSite = "/", 86400, http.SameSiteLaxMode
	}
	out[0].Secure = true
	return out
}

// Down makes the discovery document and /healthz fail, as a provider that is
// away.
func (p *Provider) Down(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
}

// Edit changes the claims of the next tokens before they are signed.
func (p *Provider) Edit(f func(map[string]any)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.edit = f
}

// Sign replaces the signing of the next tokens.
func (p *Provider) Sign(f func(map[string]any) string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sign = f
}

// TokenRequests is how many requests reached the token endpoint.
func (p *Provider) TokenRequests() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tokens
}

// Hold keeps every request at the token endpoint waiting until release, as a
// provider that is slow.
func (p *Provider) Hold() (release func()) {
	hold := make(chan struct{})
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hold = hold
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.hold = nil
		close(hold)
	})
}

// Held is how many requests wait at the token endpoint now.
func (p *Provider) Held() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held
}

// LastAuthRequest is the query of the last authorization request.
func (p *Provider) LastAuthRequest() url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastAuth
}

// LastSignOut is the query of the last sign-out sent here, nil without one.
func (p *Provider) LastSignOut() url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastOut
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	prefix := ""
	if u, err := url.Parse(p.Issuer); err == nil {
		prefix = strings.TrimRight(u.Path, "/")
	}
	path, ok := strings.CutPrefix(r.URL.Path, prefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch {
	case r.Method == http.MethodGet && path == "/.well-known/openid-configuration":
		p.serveDiscovery(w)
	case r.Method == http.MethodGet && path == "/jwks":
		p.serveKeys(w)
	case r.Method == http.MethodGet && path == "/auth":
		p.serveAuthorize(w, r)
	case r.Method == http.MethodGet && path == "/end_session" && p.Asterfield:
		p.serveEndSession(w, r)
	case r.Method == http.MethodGet && path == "/healthz" && p.Asterfield:
		p.serveHealth(w)
	case r.Method == http.MethodGet && path == "/account" && p.Asterfield:
		p.serveAccount(w, r)
	case r.Method == http.MethodGet && path == "/auth/pick":
		p.servePick(w, r)
	case r.Method == http.MethodPost && path == "/token":
		p.serveToken(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *Provider) serveDiscovery(w http.ResponseWriter) {
	p.mu.Lock()
	down := p.down
	p.mu.Unlock()
	if down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	doc := map[string]any{
		"issuer":                   p.Issuer,
		"authorization_endpoint":   p.Issuer + "/auth",
		"token_endpoint":           p.Issuer + "/token",
		"jwks_uri":                 p.Issuer + "/jwks",
		"response_types_supported": []string{"code"},
		"subject_types_supported":  []string{"public"},
		// RS512 is listed so a test proves the client's own restriction to
		// RS256, not this document's: a client that believed it would take it.
		"id_token_signing_alg_values_supported": []string{"RS256", "RS512", "ES256", "EdDSA"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"code_challenge_methods_supported":      []string{"S256", "plain"},
		"scopes_supported":                      []string{"openid", "profile"},
	}
	if p.Asterfield {
		doc["end_session_endpoint"] = p.Issuer + "/end_session"
	}
	_ = json.NewEncoder(w).Encode(doc)
}

func (p *Provider) serveHealth(w http.ResponseWriter) {
	p.mu.Lock()
	down := p.down
	p.mu.Unlock()
	if down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok"))
}

// here is who is signed in there in the browser, and since when.
func (p *Provider) here(r *http.Request) (Identity, time.Time, bool) {
	c, err := r.Cookie(hereCookie)
	if err != nil {
		return Identity{}, time.Time{}, false
	}
	sub, at, _ := strings.Cut(c.Value, ".")
	sub, _ = url.QueryUnescape(sub)
	sec, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return Identity{}, time.Time{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	people := p.people
	if p.next != nil {
		people = append([]Identity{*p.next}, people...)
	}
	for _, who := range people {
		if who.Sub == sub {
			return who, time.Unix(sec, 0), true
		}
	}
	return Identity{}, time.Time{}, false
}

func (p *Provider) leave(w http.ResponseWriter) {
	for _, name := range []string{MarkCookie, hereCookie} {
		http.SetCookie(w, &http.Cookie{Name: name, Path: "/", MaxAge: -1, SameSite: http.SameSiteLaxMode})
	}
}

// serveAccount is the person's own page there, for the stand: signing in is
// what they do on another site of Asterfield before they open this one.
func (p *Provider) serveAccount(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p.mu.Lock()
	people := append([]Identity(nil), p.people...)
	p.mu.Unlock()
	if n, err := strconv.Atoi(q.Get("in")); err == nil && n >= 0 && n < len(people) {
		for _, c := range p.Mark(people[n], p.now()) {
			http.SetCookie(w, c)
		}
		http.Redirect(w, r, p.Issuer+"/account", http.StatusFound)
		return
	}
	who, _, ok := p.here(r)
	switch {
	case q.Has("out"):
		p.leave(w)
	case q.Has("disconnect") && ok:
		p.Disconnect(who.Sub)
	default:
		var b strings.Builder
		b.WriteString(pageHead("Asterfield account"))
		if ok {
			p.mu.Lock()
			gone := p.gone[who.Sub]
			p.mu.Unlock()
			state := "maply is let in without a question"
			if gone {
				state = "maply is disconnected"
			}
			fmt.Fprintf(&b, `<p>Signed in: %s. %s.</p><a class="no" href="?out">Sign out here</a><a class="no" href="?disconnect">Disconnect maply</a>`, html.EscapeString(who.Label()), state)
		}
		b.WriteString(`<p>Sign in, as on another site:</p>`)
		for i, x := range people {
			fmt.Fprintf(&b, `<a href="?in=%d">%s</a>`, i, html.EscapeString(x.Label()))
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
		return
	}
	http.Redirect(w, r, p.Issuer+"/account", http.StatusFound)
}

func (p *Provider) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// serveEndSession signs the browser out of the provider and sends it back to
// the service, as the Asterfield account does with a hint that is good.
func (p *Provider) serveEndSession(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p.mu.Lock()
	p.lastOut = q
	p.mu.Unlock()
	to := q.Get("post_logout_redirect_uri")
	if q.Get("id_token_hint") == "" || to == "" {
		to = p.Issuer + "/account"
	} else {
		p.leave(w)
	}
	http.Redirect(w, r, to, http.StatusFound)
}

func (p *Provider) serveKeys(w http.ResponseWriter) {
	k := Key()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "test-key",
		"n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes()),
	}}})
}

func (p *Provider) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p.mu.Lock()
	p.lastAuth = q
	next, deny := p.next, p.deny
	p.mu.Unlock()
	if q.Get("client_id") != p.ClientID || q.Get("response_type") != "code" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" ||
		q.Get("redirect_uri") == "" || !strings.Contains(" "+q.Get("scope")+" ", " openid ") {
		http.Error(w, "invalid_request", http.StatusBadRequest)
		return
	}
	// Whoever a test signs in next is who signs in, not who did before.
	if p.Asterfield && (q.Get("prompt") == "none" || q.Get("prompt") == "" && next == nil && !deny) && p.silently(w, r, q) {
		return
	}
	switch {
	case deny:
		p.back(w, r, q, nil, time.Time{})
	case next != nil:
		p.back(w, r, q, next, p.now())
	default:
		p.showPick(w, q)
	}
}

// silently answers for whoever is signed in there in the browser, when there
// is nothing to ask. With prompt=none it answers in any case.
func (p *Provider) silently(w http.ResponseWriter, r *http.Request, q url.Values) bool {
	none := q.Get("prompt") == "none"
	who, since, ok := p.here(r)
	p.mu.Lock()
	refuse, gone := p.refuse, p.gone[who.Sub]
	p.mu.Unlock()
	switch {
	case none && refuse != "":
	case ok && !gone:
		p.back(w, r, q, &who, since)
		return true
	case ok:
		refuse = "interaction_required"
	default:
		refuse = "login_required"
	}
	if none {
		p.answer(w, r, q, url.Values{"error": {refuse}})
	}
	return none
}

// back sends the browser to the redirect URI with a code for who, signed in
// there since, or with access_denied when who is nil.
func (p *Provider) back(w http.ResponseWriter, r *http.Request, q url.Values, who *Identity, since time.Time) {
	if who == nil {
		p.answer(w, r, q, url.Values{"error": {"access_denied"}})
		return
	}
	c := randHex()
	p.mu.Lock()
	p.codes[c] = &code{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), redirect: q.Get("redirect_uri"), who: *who, since: since}
	p.mu.Unlock()
	if p.Asterfield {
		for _, k := range p.Mark(*who, since) {
			http.SetCookie(w, k)
		}
	}
	p.answer(w, r, q, url.Values{"code": {c}})
}

// answer sends the browser to the redirect URI with what the service is told.
func (p *Provider) answer(w http.ResponseWriter, r *http.Request, q, what url.Values) {
	to, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "invalid_request", http.StatusBadRequest)
		return
	}
	out := to.Query()
	for k, v := range what {
		out[k] = v
	}
	out.Set("state", q.Get("state"))
	if p.Asterfield {
		out.Set("iss", p.Issuer)
	}
	to.RawQuery = out.Encode()
	http.Redirect(w, r, to.String(), http.StatusFound)
}

func pageHead(name string) string {
	return `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">` +
		`<title>` + name + ` (fake)</title><style>body{font:16px system-ui;max-width:420px;margin:40px auto;padding:0 16px}` +
		`a{display:block;padding:12px 14px;margin:8px 0;border:1px solid #888;border-radius:10px;color:inherit;text-decoration:none}` +
		`a.no{border-style:dashed}</style><h1>` + name + ` (fake)</h1>`
}

func (p *Provider) showPick(w http.ResponseWriter, q url.Values) {
	id := randHex()
	p.mu.Lock()
	p.waiting[id] = pending{q: q}
	people := append([]Identity(nil), p.people...)
	p.mu.Unlock()
	name := "Google"
	if p.Telegram {
		name = "Telegram"
	}
	if p.Asterfield {
		name = "Asterfield account"
	}
	var b strings.Builder
	b.WriteString(pageHead(name+" sign-in") + `<p>Who signs in?</p>`)
	for i, who := range people {
		fmt.Fprintf(&b, `<a href="%s/auth/pick?req=%s&who=%d">%s</a>`, html.EscapeString(p.Issuer), id, i, html.EscapeString(who.Label()))
	}
	fmt.Fprintf(&b, `<a class="no" href="%s/auth/pick?req=%s&who=-1">Cancel</a>`, html.EscapeString(p.Issuer), id)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

func (p *Provider) servePick(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p.mu.Lock()
	req, ok := p.waiting[q.Get("req")]
	delete(p.waiting, q.Get("req"))
	people := p.people
	p.mu.Unlock()
	if !ok {
		http.Error(w, "this sign-in is over", http.StatusBadRequest)
		return
	}
	n, err := strconv.Atoi(q.Get("who"))
	if err != nil || n >= len(people) {
		http.Error(w, "no such person", http.StatusBadRequest)
		return
	}
	if n < 0 {
		p.back(w, r, req.q, nil, time.Time{})
		return
	}
	who := people[n]
	p.mu.Lock()
	delete(p.gone, who.Sub)
	p.mu.Unlock()
	p.back(w, r, req.q, &who, p.now())
}

func (p *Provider) serveToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	id, secret, basic := r.BasicAuth()
	// RFC 6749 2.3.1: both are form-urlencoded before they are joined.
	id, _ = url.QueryUnescape(id)
	secret, _ = url.QueryUnescape(secret)
	p.mu.Lock()
	defer p.mu.Unlock()
	if hold := p.hold; hold != nil {
		p.held++
		p.mu.Unlock()
		select {
		case <-hold:
		case <-r.Context().Done():
		}
		p.mu.Lock()
		p.held--
	}
	p.tokens++
	refuse := func(status int, e string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":%q,"error_description":"DO-NOT-LOG provider detail"}`, e)
	}
	c := p.codes[r.PostForm.Get("code")]
	switch {
	case !basic || id != p.ClientID || secret != p.ClientSecret || r.PostForm.Has("client_secret"):
		refuse(http.StatusUnauthorized, "invalid_client")
		return
	case r.PostForm.Get("grant_type") != "authorization_code" || c == nil || c.used:
		refuse(http.StatusBadRequest, "invalid_grant")
		return
	case r.PostForm.Get("redirect_uri") != c.redirect:
		refuse(http.StatusBadRequest, "invalid_grant")
		return
	}
	c.used = true
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if b64(sum[:]) != c.challenge {
		refuse(http.StatusBadRequest, "invalid_grant")
		return
	}
	now := p.now()
	claims := map[string]any{
		"iss": p.Issuer, "aud": p.ClientID, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "nonce": c.nonce,
	}
	if p.Asterfield {
		for k, v := range c.who.AsterfieldClaims() {
			claims[k] = v
		}
		claims["auth_time"] = c.since.Unix()
	} else if p.Telegram {
		sub := c.who.Sub
		if sub == "" {
			sub = "tg-opaque-" + strconv.FormatInt(c.who.ID*7919, 36)
		}
		claims["sub"], claims["id"], claims["name"], claims["preferred_username"] = sub, c.who.ID, c.who.Name, c.who.Username
	} else {
		claims["sub"] = c.who.Sub
	}
	if p.edit != nil {
		p.edit(claims)
	}
	token := SignRS256(claims)
	if p.sign != nil {
		token = p.sign(claims)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "access-token-DO-NOT-LOG", "token_type": "Bearer", "expires_in": 3600, "id_token": token,
	})
}

// Keys: the one every fake publishes, and one none does.

var (
	keyOnce       sync.Once
	theKey, other *rsa.PrivateKey
)

func keys() {
	keyOnce.Do(func() {
		var err error
		if theKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if other, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
	})
}

// Key is the key the fakes publish.
func Key() *rsa.PrivateKey { keys(); return theKey }

// OtherKey is a key no fake publishes.
func OtherKey() *rsa.PrivateKey { keys(); return other }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func randHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x", b)
}

// JWT joins a header and claims and signs the result with sign.
func JWT(header, claims map[string]any, sign func(input string) []byte) string {
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	input := b64(h) + "." + b64(c)
	return input + "." + b64(sign(input))
}

func rsaSign(key *rsa.PrivateKey, h crypto.Hash) func(string) []byte {
	return func(input string) []byte {
		var sum []byte
		if h == crypto.SHA512 {
			s := sha512.Sum512([]byte(input))
			sum = s[:]
		} else {
			s := sha256.Sum256([]byte(input))
			sum = s[:]
		}
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, h, sum)
		if err != nil {
			panic(err)
		}
		return sig
	}
}

// SignRS256 is the token a provider would send: RS256 with the published key.
func SignRS256(claims map[string]any) string {
	return JWT(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "test-key"}, claims, rsaSign(Key(), crypto.SHA256))
}

// SignOtherKey is RS256 with a key nobody publishes.
func SignOtherKey(claims map[string]any) string {
	return JWT(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "test-key"}, claims, rsaSign(OtherKey(), crypto.SHA256))
}

// SignRS512 uses the published key and an algorithm the client does not take.
func SignRS512(claims map[string]any) string {
	return JWT(map[string]any{"alg": "RS512", "typ": "JWT", "kid": "test-key"}, claims, rsaSign(Key(), crypto.SHA512))
}

// SignHS256WithPublicKey is the old confusion: the public key, which anyone
// has, used as an HMAC secret.
func SignHS256WithPublicKey(claims map[string]any) string {
	return JWT(map[string]any{"alg": "HS256", "typ": "JWT", "kid": "test-key"}, claims, func(input string) []byte {
		m := hmac.New(sha256.New, Key().N.Bytes())
		m.Write([]byte(input))
		return m.Sum(nil)
	})
}

// SignNone is an unsigned token.
func SignNone(claims map[string]any) string {
	return JWT(map[string]any{"alg": "none", "typ": "JWT"}, claims, func(string) []byte { return nil })
}
