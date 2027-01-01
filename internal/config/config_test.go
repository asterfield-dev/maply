// SPDX-License-Identifier: Apache-2.0
package config

import (
	"os"
	"path/filepath"
	"testing"
)

func setRequired(t *testing.T) {
	t.Helper()
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:abc")
	t.Setenv("DATABASE_URL", "postgres://maply@localhost/maply")
	t.Setenv("HTTP_ADDR", "")
	t.Setenv("LOG_LEVEL", "")
	t.Setenv("AUTO_MIGRATE", "")
	t.Setenv("TELEGRAM_API_BASE", "")
	t.Setenv("APP_URL", "")
	t.Setenv("CARD_RENDERER_URL", "")
	t.Setenv("CARD_PAGE_URL", "")
	for _, k := range []string{"TELEGRAM_LOGIN_CLIENT_ID", "TELEGRAM_LOGIN_CLIENT_SECRET", "GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET",
		"ASTERFIELD_ISSUER", "ASTERFIELD_CLIENT_ID", "ASTERFIELD_CLIENT_SECRET", "ASTERFIELD_CLIENT_SECRET_FILE"} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	setRequired(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":8080" || cfg.TelegramAPIBase != DefaultTelegramAPIBase || cfg.LogLevel != "info" || !cfg.AutoMigrate {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestLoadRequiresSecrets(t *testing.T) {
	for _, key := range []string{"TELEGRAM_BOT_TOKEN", "DATABASE_URL"} {
		t.Run(key, func(t *testing.T) {
			setRequired(t)
			t.Setenv(key, " ")
			if _, err := Load(); err == nil {
				t.Fatalf("Load succeeded without %s", key)
			}
		})
	}
}

func TestLoadRejectsBadAutoMigrate(t *testing.T) {
	setRequired(t)
	t.Setenv("AUTO_MIGRATE", "sometimes")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted AUTO_MIGRATE=sometimes")
	}
}

func TestLoadRejectsAPIBaseWithoutScheme(t *testing.T) {
	setRequired(t)
	t.Setenv("TELEGRAM_API_BASE", "api.telegram.org")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted TELEGRAM_API_BASE without a scheme")
	}
}

func TestLoadRejectsAppURLWithoutHTTPS(t *testing.T) {
	setRequired(t)
	t.Setenv("APP_URL", "http://maply.example")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted an http APP_URL")
	}
	t.Setenv("APP_URL", "https://maply.example/")
	cfg, err := Load()
	if err != nil || cfg.AppURL != "https://maply.example/" {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
}

func TestCardsAreOffUnlessARendererIsNamed(t *testing.T) {
	setRequired(t)
	cfg, err := Load()
	if err != nil || cfg.CardRendererURL != "" {
		t.Fatalf("cfg = %+v, %v", cfg, err)
	}
	t.Setenv("CARD_RENDERER_URL", "http://card-renderer:9222/")
	t.Setenv("CARD_PAGE_URL", "http://maply-bot:8080/")
	cfg, err = Load()
	if err != nil || cfg.CardRendererURL != "http://card-renderer:9222" || cfg.CardPageURL != "http://maply-bot:8080" {
		t.Fatalf("cfg = %+v, %v", cfg, err)
	}
}

func TestCardRendererNeedsAPageURLAndSchemes(t *testing.T) {
	for name, env := range map[string][2]string{
		"no page url":        {"http://card-renderer:9222", ""},
		"renderer no scheme": {"card-renderer:9222", "http://maply-bot:8080"},
		"page no scheme":     {"http://card-renderer:9222", "maply-bot:8080"},
		"ftp renderer":       {"ftp://card-renderer:9222", "http://maply-bot:8080"},
	} {
		setRequired(t)
		t.Setenv("CARD_RENDERER_URL", env[0])
		t.Setenv("CARD_PAGE_URL", env[1])
		if _, err := Load(); err == nil {
			t.Errorf("%s: Load accepted %q and %q", name, env[0], env[1])
		}
	}
}

func TestSignInsAreOffWithoutKeys(t *testing.T) {
	setRequired(t)
	cfg, err := Load()
	if err != nil || cfg.TelegramLogin() || cfg.GoogleLogin() {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
}

func TestSignInKeysGoInPairsWithAnAppURL(t *testing.T) {
	setRequired(t)
	t.Setenv("GOOGLE_CLIENT_ID", "g.apps.googleusercontent.com")
	t.Setenv("APP_URL", "https://maply.example")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted a Google id without its secret")
	}
	t.Setenv("GOOGLE_CLIENT_SECRET", "s")
	t.Setenv("APP_URL", "")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted a sign-in without APP_URL")
	}
	t.Setenv("APP_URL", "https://maply.example")
	t.Setenv("TELEGRAM_LOGIN_CLIENT_ID", "123")
	t.Setenv("TELEGRAM_LOGIN_CLIENT_SECRET", "t")
	cfg, err := Load()
	if err != nil || !cfg.GoogleLogin() || !cfg.TelegramLogin() {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
}

func TestAsterfieldIsOneSettingAway(t *testing.T) {
	setRequired(t)
	t.Setenv("APP_URL", "https://maply.example")
	// Without the issuer the rest is not looked at, a missing file included:
	// taking it away alone brings maply's own sign-ins back.
	t.Setenv("ASTERFIELD_CLIENT_ID", "maply")
	t.Setenv("ASTERFIELD_CLIENT_SECRET_FILE", filepath.Join(t.TempDir(), "missing"))
	if cfg, err := Load(); err != nil || cfg.AsterfieldLogin() || cfg.AsterfieldClientID != "" {
		t.Fatalf("without the issuer: %+v, %v", cfg, err)
	}
	t.Setenv("ASTERFIELD_ISSUER", "https://account.example/")
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted a secret file that is not there")
	}
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte("from-the-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASTERFIELD_CLIENT_SECRET_FILE", file)
	cfg, err := Load()
	if err != nil || !cfg.AsterfieldLogin() || cfg.AsterfieldIssuer != "https://account.example" || cfg.AsterfieldClientSecret != "from-the-file" {
		t.Fatalf("cfg = %+v, %v", cfg, err)
	}
	for name, env := range map[string]map[string]string{
		"two secrets":   {"ASTERFIELD_CLIENT_SECRET": "s"},
		"no secret":     {"ASTERFIELD_CLIENT_SECRET_FILE": ""},
		"no client id":  {"ASTERFIELD_CLIENT_ID": ""},
		"no app url":    {"APP_URL": ""},
		"a http issuer": {"ASTERFIELD_ISSUER": "http://account.example"},
		"not a URL":     {"ASTERFIELD_ISSUER": "account.example"},
	} {
		t.Run(name, func(t *testing.T) {
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil {
				t.Fatal("Load accepted it")
			}
		})
	}
}
