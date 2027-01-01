// SPDX-License-Identifier: Apache-2.0
package oidc_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/asterfield-dev/maply/internal/oidc"
	"github.com/asterfield-dev/maply/internal/oidc/oidctest"
)

const signOut = "http://schemas.openid.net/event/backchannel-logout"

func TestVerifyEvent(t *testing.T) {
	fake, p := provider(t, false)
	ctx := context.Background()
	one := map[string]any{signOut: map[string]any{"x": 1}}
	ev, err := p.VerifyEvent(ctx, fake.EventToken("s-1", "j-1", one, nil))
	if err != nil || ev.Subject != "s-1" || ev.ID != "j-1" || ev.Type != signOut || string(ev.Body) != `{"x":1}` {
		t.Fatalf("event = %+v, %v", ev, err)
	}
	if ev, err := p.VerifyEvent(ctx, fake.EventToken("s-1", "j-1", one, func(c map[string]any) { c["aud"] = []string{"other", clientID} })); err != nil || ev == nil {
		t.Fatalf("one of several audiences = %v", err)
	}

	// When it happened, of which browser, and for how long a name is good.
	now := time.Now()
	for name, c := range map[string]struct {
		edit func(map[string]any)
		at   time.Time
	}{
		"days ago":          {func(c map[string]any) { c["toe"] = now.Add(-72 * time.Hour).Unix() }, now.Add(-72 * time.Hour)},
		"it does not say":   {func(c map[string]any) { delete(c, "toe") }, now},
		"after it was told": {func(c map[string]any) { c["toe"] = now.Add(72 * time.Hour).Unix() }, now},
	} {
		ev, err := p.VerifyEvent(ctx, fake.EventToken("s-1", "j-1", one, func(m map[string]any) { m["iat"], m["sid"] = now.Unix(), "b-1"; c.edit(m) }))
		if err != nil || ev.At.Unix() != c.at.Unix() || ev.SID != "b-1" {
			t.Errorf("%s = %+v, %v; want %s", name, ev, err, c.at)
		}
	}

	set := func(k string, v any) func(map[string]any) { return func(c map[string]any) { c[k] = v } }
	drop := func(k string) func(map[string]any) { return func(c map[string]any) { delete(c, k) } }
	for name, c := range map[string]struct {
		edit func(map[string]any)
		want string
	}{
		"another audience": {set("aud", "framy"), oidc.CodeToken},
		"another issuer":   {set("iss", "https://evil.test"), oidc.CodeToken},
		"expired":          {set("exp", now.Add(-time.Second).Unix()), oidc.CodeToken},
		"no exp":           {drop("exp"), oidc.CodeToken},
		"no iat":           {drop("iat"), oidc.CodeEvent},
		"from the future":  {set("iat", now.Add(10*time.Minute).Unix()), oidc.CodeEvent},
		// A long exp does not keep an event good for longer.
		"old":        {func(c map[string]any) { c["iat"], c["exp"] = now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix() }, oidc.CodeEvent},
		"no jti":     {drop("jti"), oidc.CodeEvent},
		"no sub":     {drop("sub"), oidc.CodeEvent},
		"a long sid": {set("sid", strings.Repeat("s", 256)), oidc.CodeEvent},
		"a nonce":    {set("nonce", "n"), oidc.CodeEvent},
		"no events":  {drop("events"), oidc.CodeEvent},
		"two events": {set("events", map[string]any{signOut: json.RawMessage(`{}`), "other": json.RawMessage(`{}`)}), oidc.CodeEvent},
	} {
		if ev, err := p.VerifyEvent(ctx, fake.EventToken("s-1", "j-1", one, c.edit)); code2(err) != c.want || ev != nil {
			t.Errorf("%s = %+v, %v; want %s", name, ev, err, c.want)
		}
	}
	for name, c := range map[string]struct{ raw, want string }{
		"another key":  {fake.EventTokenAs("logout+jwt", oidctest.OtherKey(), "s-1", "j-1", one), oidc.CodeToken},
		"an id_token":  {fake.EventTokenAs("JWT", oidctest.Key(), "s-1", "j-1", one), oidc.CodeEvent},
		"not a token":  {"nonsense", oidc.CodeToken},
		"nothing":      {"", oidc.CodeToken},
		"unsigned":     {oidctest.SignNone(map[string]any{"iss": fake.Issuer}), oidc.CodeToken},
		"HS256":        {oidctest.SignHS256WithPublicKey(map[string]any{"iss": fake.Issuer}), oidc.CodeToken},
		"another type": {fake.EventTokenAs("at+jwt", oidctest.Key(), "s-1", "j-1", one), oidc.CodeEvent},
	} {
		if ev, err := p.VerifyEvent(ctx, c.raw); code2(err) != c.want || ev != nil {
			t.Errorf("%s = %+v, %v; want %s", name, ev, err, c.want)
		}
	}

	down, q := provider(t, false)
	down.Down(true)
	if _, err := q.VerifyEvent(ctx, down.EventToken("s-1", "j-1", one, nil)); code2(err) != oidc.CodeUnavailable {
		t.Fatalf("with the provider away = %v", err)
	}
}
