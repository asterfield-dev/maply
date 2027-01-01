// SPDX-License-Identifier: Apache-2.0

// Package oidc signs a browser in with an OpenID Connect provider through
// the server: the authorization code flow with PKCE S256, a state and a
// nonce on every sign-in, and the id_token checked here. maply uses it for
// the Asterfield account, and for Telegram (oauth.telegram.org) and Google
// without it; none gets a script on the page.
//
// The caller keeps the state, the nonce and the verifier between the two
// legs and compares the state itself; Exchange checks the nonce, because
// go-oidc's Verify does not.
package oidc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Config is one provider's client.
type Config struct {
	// Issuer is the provider's issuer; its discovery document is read on the
	// first sign-in.
	Issuer       string
	ClientID     string
	ClientSecret string
	// RedirectURL is this site's callback, registered with the provider.
	RedirectURL string
	Scopes      []string
	// AuthParams go into the authorization request as they are, such as
	// Google's prompt=select_account.
	AuthParams map[string]string
	// HTTP makes the calls to the provider. It is copied and never follows a
	// redirect: the client secret travels in a header.
	HTTP *http.Client
	Now  func() time.Time
}

// Provider is a configured client. Its methods are safe for concurrent use.
type Provider struct {
	cfg  Config
	http *http.Client
	now  func() time.Time

	mu   sync.Mutex
	disc *discovered
}

type discovered struct {
	oauth    *oauth2.Config
	verifier *gooidc.IDTokenVerifier
	// endSession is where a browser signs out of the provider, empty for one
	// that has no such address.
	endSession string
}

// New builds the client. It makes no network call.
func New(cfg Config) *Provider {
	hc := &http.Client{Timeout: 10 * time.Second}
	if cfg.HTTP != nil {
		c := *cfg.HTTP
		hc = &c
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Provider{cfg: cfg, http: hc, now: now}
}

// Error is a failed step with a code fit for a log line. Err may hold more,
// but never a token, a code or the provider's error description.
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string { return e.Code + ": " + e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// The codes of Error.
const (
	// CodeUnavailable is a provider whose discovery document did not come.
	CodeUnavailable = "unavailable"
	// CodeExchange is a token endpoint that refused the code: used, expired,
	// a verifier that does not match, a client it does not know.
	CodeExchange = "exchange"
	// CodeToken is an id_token that is missing or does not verify: the
	// signature, the algorithm, the issuer, the audience or the expiry.
	CodeToken = "token"
	// CodeNonce is an id_token whose nonce is not this sign-in's.
	CodeNonce = "nonce"
)

func fail(code string, err error) error { return &Error{Code: code, Err: err} }

// discover reads the discovery document once, on the first sign-in, and
// keeps the result. A failure is not kept: the next attempt asks again.
func (p *Provider) discover(ctx context.Context) (*discovered, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.disc != nil {
		return p.disc, nil
	}
	prov, err := gooidc.NewProvider(gooidc.ClientContext(ctx, p.http), p.cfg.Issuer)
	if err != nil {
		return nil, fail(CodeUnavailable, fmt.Errorf("discover: %w", err))
	}
	ep := prov.Endpoint()
	// Said outright: auto-detection would try the body first and, on a
	// refusal, the header, which is a second request carrying the secret.
	ep.AuthStyle = oauth2.AuthStyleInHeader
	var more struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if err := prov.Claims(&more); err != nil {
		return nil, fail(CodeUnavailable, fmt.Errorf("discover: %w", err))
	}
	p.disc = &discovered{
		endSession: more.EndSession,
		oauth: &oauth2.Config{
			ClientID: p.cfg.ClientID, ClientSecret: p.cfg.ClientSecret,
			Endpoint: ep, RedirectURL: p.cfg.RedirectURL, Scopes: p.cfg.Scopes,
		},
		// The discovery document may list algorithms this verifier would
		// take; the list is cut to RS256, which both providers sign with.
		// The context only carries the HTTP client for the key set.
		verifier: prov.VerifierContext(gooidc.ClientContext(context.Background(), keysClient(p.http, p.now)), &gooidc.Config{
			ClientID:             p.cfg.ClientID,
			SupportedSigningAlgs: []string{gooidc.RS256},
			Now:                  p.now,
		}),
	}
	return p.disc, nil
}

// NewVerifier is a fresh PKCE verifier.
func NewVerifier() string { return oauth2.GenerateVerifier() }

// AuthURL is where the browser goes to sign in: the provider's authorization
// endpoint with the state, the nonce and the S256 challenge of verifier.
func (p *Provider) AuthURL(ctx context.Context, state, nonce, verifier string) (string, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier), gooidc.Nonce(nonce)}
	for k, v := range p.cfg.AuthParams {
		opts = append(opts, oauth2.SetAuthURLParam(k, v))
	}
	return d.oauth.AuthCodeURL(state, opts...), nil
}

// Token is a verified id_token.
type Token struct {
	// Subject is the `sub` claim, SID the browser's session at the provider
	// when it says one.
	Subject string
	SID     string
	// At is when it was made, by the provider's clock, and Since when the
	// person signed in there in this browser (auth_time), zero when it does
	// not say.
	At    time.Time
	Since time.Time
	// Raw is the token itself: it tells the provider whose sign-out it is.
	Raw    string
	claims json.RawMessage
}

// Claims decodes the id_token's claims into v.
func (t *Token) Claims(v any) error { return json.Unmarshal(t.claims, v) }

// Exchange trades the code, with the PKCE verifier and the client
// authenticated in a header, for tokens, verifies the id_token and checks
// that it carries nonce.
func (p *Provider) Exchange(ctx context.Context, code, verifier, nonce string) (*Token, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	ctx = gooidc.ClientContext(ctx, p.http)
	tok, err := d.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		// An oauth2.RetrieveError carries the provider's body; its status and
		// error code are all that is kept.
		var re *oauth2.RetrieveError
		if errors.As(err, &re) {
			status := ""
			if re.Response != nil {
				status = re.Response.Status
			}
			err = fmt.Errorf("the token endpoint refused the code: %s %s", status, re.ErrorCode)
		}
		return nil, fail(CodeExchange, err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, fail(CodeToken, errors.New("no id_token in the token response"))
	}
	idt, err := d.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, fail(CodeToken, err)
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(nonce)) != 1 {
		return nil, fail(CodeNonce, errors.New("nonce does not match"))
	}
	var claims json.RawMessage
	if err := idt.Claims(&claims); err != nil {
		return nil, fail(CodeToken, err)
	}
	var c struct {
		SID      string `json:"sid"`
		AuthTime int64  `json:"auth_time"`
	}
	if err := json.Unmarshal(claims, &c); err != nil {
		return nil, fail(CodeToken, errors.New("unreadable sid or auth_time"))
	}
	out := &Token{Subject: idt.Subject, SID: c.SID, At: idt.IssuedAt, Raw: raw, claims: claims}
	if c.AuthTime > 0 {
		out.Since = time.Unix(c.AuthTime, 0)
	}
	return out, nil
}

// EndSessionURL is where the browser goes to sign out of the provider too
// (OpenID Connect RP-Initiated Logout): hint is the ID token its session began
// with, and back where the provider sends it then. The provider is asked
// first whether it is there, for a browser sent to one that is away would see
// an error of its own and nothing else.
func (p *Provider) EndSessionURL(ctx context.Context, hint, back string) (string, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	to, err := url.Parse(d.endSession)
	if err != nil || d.endSession == "" {
		return "", fail(CodeUnavailable, errors.New("no address to sign out at"))
	}
	ctx, cancel := context.WithTimeout(ctx, awayAfter)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.cfg.Issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return "", fail(CodeUnavailable, err)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return "", fail(CodeUnavailable, errors.New("no answer"))
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fail(CodeUnavailable, fmt.Errorf("the answer is %d", resp.StatusCode))
	}
	q := to.Query()
	q.Set("id_token_hint", hint)
	q.Set("post_logout_redirect_uri", back)
	to.RawQuery = q.Encode()
	return to.String(), nil
}

// Ready reports whether a browser that did not ask for it can be sent to the
// provider: /healthz under the issuer, which the Asterfield account has,
// answers 200, and the addresses are known.
func (p *Provider) Ready(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.cfg.Issuer, "/")+"/healthz", nil)
	if err != nil {
		return fail(CodeUnavailable, err)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return fail(CodeUnavailable, errors.New("no answer"))
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail(CodeUnavailable, fmt.Errorf("the answer is %d", resp.StatusCode))
	}
	_, err = p.discover(ctx)
	return err
}

// awayAfter is how long a person who signs out waits for the provider.
const awayAfter = 3 * time.Second
