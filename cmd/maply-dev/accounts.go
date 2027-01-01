// SPDX-License-Identifier: Apache-2.0
package main

import (
	"context"
	"flag"
	"fmt"
	"html/template"
	"net/http"
	"strings"

	"github.com/asterfield-dev/maply/internal/account"
	"github.com/asterfield-dev/maply/internal/oidc/oidctest"
)

// Sign-in on the stand: fake Telegram and Google providers served by the
// stand itself, each with a page to pick who signs in. The site's sign-in
// goes through them exactly as through the real ones, code, PKCE and all.
//
// With -asterfield the site signs in through the Asterfield account instead:
// "fake" is one the stand serves itself, an address is a real one, such as the
// account repository's own `account dev`.
//
// The session cookie is __Host- and Secure: browsers keep it on
// http://127.0.0.1 and http://localhost, so open the stand at the address it
// prints, the one the providers send the browser back to.

const accountsKey = "maply-dev-accounts"

func init() {
	Register(Extension{Name: "accounts", Mount: mountAccounts, Panel: accountsPanel})
}

// googlePeople are Google accounts of the stand: two of its players and
// someone who plays on the site only.
var googlePeople = []oidctest.Identity{
	{Sub: "dev-google-1001", Name: "Аня"},
	{Sub: "dev-google-1002", Name: "Боря"},
	{Sub: "dev-google-9001", Name: "Only Google"},
}

var (
	asterfieldAt     = flag.String("asterfield", envOr("MAPLY_DEV_ASTERFIELD", ""), "sign in through the Asterfield account: \"fake\", or the issuer of one that runs (empty: Telegram and Google)")
	asterfieldSecret = flag.String("asterfield-secret", envOr("MAPLY_DEV_ASTERFIELD_SECRET", "dev-secret-of-maply"), "the client secret of maply at a real -asterfield")
)

func mountAccounts(e *Env, mux *http.ServeMux) {
	base := "http://" + e.Addr
	telegram := oidctest.New(base+"/dev/accounts/telegram", "123456", "dev-telegram-secret", true)
	google := oidctest.New(base+"/dev/accounts/google", "dev-google-client", "dev-google-secret", false)
	var people []oidctest.Identity
	for _, p := range e.Players {
		people = append(people, oidctest.Identity{ID: p.ID, Name: p.Name, Username: p.Username})
	}
	telegram.SetPeople(people)
	google.SetPeople(googlePeople)
	mux.Handle("/dev/accounts/telegram/", telegram)
	mux.Handle("/dev/accounts/google/", google)

	svc := account.New(account.Config{
		Store: e.Store, Key: e.Signer.Key(accountsKey), InitData: e.API.InitData, Zones: e.Zones,
		AppURL: base, Log: e.Log, Now: e.Clock.Now,
	})
	svc.SetTelegram(account.Telegram(telegram.Issuer, base, telegram.ClientID, telegram.ClientSecret))
	svc.SetGoogle(account.Google(google.Issuer, base, google.ClientID, google.ClientSecret))
	switch *asterfieldAt {
	case "":
	case "fake":
		ast := oidctest.New(base+"/dev/accounts/asterfield", "maply", "dev-asterfield-secret", false)
		ast.Asterfield = true
		ast.SetPeople(asterfieldPeople(e.Players))
		mux.Handle("/dev/accounts/asterfield/", ast)
		svc.SetAsterfield(account.Asterfield(ast.Issuer, base, ast.ClientID, ast.ClientSecret), ast.Issuer)
	default:
		issuer := strings.TrimRight(*asterfieldAt, "/")
		svc.SetAsterfield(account.Asterfield(issuer, base, "maply", *asterfieldSecret), issuer)
	}
	// The game's handler reads Accounts on every request.
	e.API.Accounts = svc
	mux.Handle("/auth/", svc.Middleware(svc.Handler()))
	mux.Handle("GET /privacy", svc.Privacy())
	mux.Handle("GET /about", svc.About())
	mux.HandleFunc("GET /dev/accounts/list", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(accountsList(r.Context(), e)))
	})
}

// asterfieldPeople are the same people with an Asterfield account: each player
// with their Telegram, the first two with the Google they have here too, and
// the one who has Google alone.
func asterfieldPeople(players []Player) []oidctest.Identity {
	var out []oidctest.Identity
	for i, p := range players {
		who := oidctest.Identity{Sub: fmt.Sprintf("dev-asterfield-%d", p.ID), ID: p.ID, Name: p.Name, Username: p.Username}
		if i < 2 {
			who.Googles = []string{googlePeople[i].Sub}
		}
		out = append(out, who)
	}
	only := googlePeople[len(googlePeople)-1]
	return append(out, oidctest.Identity{Sub: "dev-asterfield-9001", Name: only.Name, Googles: []string{only.Sub}})
}

// accountsList is the stand's accounts as plain lines, for a look without psql.
func accountsList(ctx context.Context, e *Env) string {
	rows, err := e.Pool.Query(ctx, `
		SELECT a.id::text, COALESCE(a.telegram_user_id::text, '-'), COALESCE(a.google_sub, '-'),
		       (SELECT count(*) FROM maply.session s WHERE s.account_id = a.id),
		       (SELECT count(*) FROM maply.site_player p WHERE p.account_id = a.id)
		  FROM maply.account a ORDER BY a.created_at`)
	if err != nil {
		return err.Error()
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString("account\ttelegram\tgoogle\tsessions\tsite players\n")
	for rows.Next() {
		var id, tgID, sub string
		var sessions, players int
		if err := rows.Scan(&id, &tgID, &sub, &sessions, &players); err != nil {
			return err.Error()
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%d\t%d\n", id, tgID, sub, sessions, players)
	}
	return b.String()
}

func accountsPanel(e *Env, r *http.Request) template.HTML {
	from := "Telegram и Google поддельные"
	switch *asterfieldAt {
	case "":
	case "fake":
		from = "Аккаунт Asterfield поддельный"
	default:
		from = "Аккаунт Asterfield настоящий, " + template.HTMLEscapeString(*asterfieldAt)
	}
	var n int
	_ = e.Pool.QueryRow(r.Context(), `SELECT count(*) FROM maply.account`).Scan(&n)
	return template.HTML(fmt.Sprintf(`<section><h2>Вход на сайте</h2>
<p>%s: «Войти» на сайте ведёт на страницу выбора, кто входит. Аккаунтов: %d.</p>
<p><a class="btn" href="/">Открыть сайт</a> <a class="btn" href="/dev/accounts/list">Аккаунты</a> <a class="btn" href="/privacy">/privacy</a></p></section>`, from, n))
}
