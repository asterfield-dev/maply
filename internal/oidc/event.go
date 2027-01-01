// SPDX-License-Identifier: Apache-2.0
package oidc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Event is a verified event token: what a provider tells the site outside of
// any sign-in, in the form of OpenID Connect Back-Channel Logout. go-oidc's
// VerifyLogout takes sign-outs alone, so the rest of the checks are here.
type Event struct {
	// Subject is whom it is about.
	Subject string
	// SID is the one session of theirs it is about, empty when it says none.
	SID string
	// ID is the token's jti, the same when the event is sent again.
	ID string
	// At is when it happened (`toe`, RFC 8417), which may be days before the
	// token was made. A token that does not say is of when it was made.
	At time.Time
	// Type is the one key of `events`, and Body what stands under it.
	Type string
	Body json.RawMessage
}

const (
	eventTokenType = "logout+jwt"
	// eventAge is how old an event token may be, whatever its exp says, and
	// eventSkew how far ahead the provider's clock may run.
	eventAge  = 5 * time.Minute
	eventSkew = time.Minute
)

// CodeEvent is an event token that is signed right and is no event.
const CodeEvent = "event"

// VerifyEvent checks an event token: the provider's signature in RS256, the
// type of the token, the issuer, the audience, the times, and that it says
// one thing about one person. The caller remembers its ID.
func (p *Provider) VerifyEvent(ctx context.Context, raw string) (*Event, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	tok, err := d.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, fail(CodeToken, err)
	}
	// An id_token is signed with the same keys for the same audience: its
	// type and its nonce tell it from an event.
	var header struct {
		Type string `json:"typ"`
	}
	head, _, _ := strings.Cut(raw, ".")
	if b, err := base64.RawURLEncoding.DecodeString(head); err != nil || json.Unmarshal(b, &header) != nil {
		return nil, fail(CodeEvent, errors.New("unreadable header"))
	}
	if t := strings.TrimPrefix(strings.ToLower(header.Type), "application/"); t != eventTokenType {
		return nil, fail(CodeEvent, fmt.Errorf("a token of the type %q", header.Type))
	}
	var c struct {
		ID     string                     `json:"jti"`
		SID    string                     `json:"sid"`
		At     int64                      `json:"toe"`
		Nonce  json.RawMessage            `json:"nonce"`
		Events map[string]json.RawMessage `json:"events"`
	}
	if err := tok.Claims(&c); err != nil {
		return nil, fail(CodeEvent, errors.New("unreadable claims"))
	}
	now := p.now()
	switch {
	case c.Nonce != nil:
		return nil, fail(CodeEvent, errors.New("a nonce"))
	case c.ID == "" || len(c.ID) > 255:
		return nil, fail(CodeEvent, errors.New("no usable jti"))
	case tok.Subject == "" || len(tok.Subject) > 255:
		return nil, fail(CodeEvent, errors.New("no usable sub"))
	case len(c.SID) > 255:
		return nil, fail(CodeEvent, errors.New("no usable sid"))
	case tok.IssuedAt.After(now.Add(eventSkew)) || tok.IssuedAt.Before(now.Add(-eventAge)):
		return nil, fail(CodeEvent, errors.New("not issued now"))
	case len(c.Events) != 1:
		return nil, fail(CodeEvent, fmt.Errorf("%d events in one token", len(c.Events)))
	}
	ev := &Event{Subject: tok.Subject, SID: c.SID, ID: c.ID, At: tok.IssuedAt}
	// Nothing happens after it was told.
	if at := time.Unix(c.At, 0); c.At > 0 && at.Before(ev.At) {
		ev.At = at
	}
	for k, v := range c.Events {
		ev.Type, ev.Body = k, v
	}
	return ev, nil
}
