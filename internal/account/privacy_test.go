// SPDX-License-Identifier: Apache-2.0
package account

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/asterfield-dev/maply/internal/i18n"
)

// The pages say what this server does: with the Asterfield account as the
// way in they speak of it, and without it not a word.
func TestThePagesKnowTheWayIn(t *testing.T) {
	own := New(Config{Key: []byte("k"), AppURL: "https://maply.test"})
	ast := New(Config{Key: []byte("k"), AppURL: "https://maply.test"})
	ast.SetAsterfield(Asterfield("https://account.test", "https://maply.test", "maply", "s"), "https://account.test")
	page := func(h http.Handler, path, lang string) string {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", path+"?lang="+lang, nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s in %s = %d", path, lang, rr.Code)
		}
		_, body, _ := strings.Cut(rr.Body.String(), "<main>")
		return body
	}
	for _, lang := range i18n.Codes() {
		pages := map[string]string{
			"own privacy": page(own.Privacy(), "/privacy", lang), "own about": page(own.About(), "/about", lang),
			"privacy": page(ast.Privacy(), "/privacy", lang), "about": page(ast.About(), "/about", lang),
		}
		for name, body := range pages {
			if strings.ContainsAny(body, "{}") || strings.Contains(body, "[a") {
				t.Errorf("%s in %s has a word left out", name, lang)
			}
			if !strings.Contains(body, "openid") && name == "own privacy" {
				t.Errorf("%s in %s does not say what Google is asked for", name, lang)
			}
		}
		if strings.Contains(pages["own privacy"], "Asterfield") || strings.Contains(pages["own privacy"], "account.test") {
			t.Errorf("privacy in %s speaks of an account this server does not use", lang)
		}
		for _, want := range []string{`href="https://account.test/account"`, `href="https://account.test/privacy"`, "Limited Use", i18n.T(lang, "acct.privacy.asterfield_h")} {
			if !strings.Contains(pages["privacy"], want) {
				t.Errorf("privacy in %s has no %q", lang, want)
			}
		}
		if strings.Contains(pages["privacy"], i18n.T(lang, "acct.privacy.google_h")) || pages["privacy"] == pages["own privacy"] || pages["about"] == pages["own about"] {
			t.Errorf("the pages in %s still speak of maply's own sign-in", lang)
		}
	}
}
