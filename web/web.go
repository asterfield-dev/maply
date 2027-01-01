// SPDX-License-Identifier: Apache-2.0

// Package web serves the Mini App: plain HTML, CSS and JavaScript embedded in
// the binary, with MapLibre, Pannellum and Sofia Sans vendored beside them.
// Only telegram-web-app.js and the map tiles come from outside; unpkg,
// jsdelivr and Google Fonts are unreliable from Russia.
//
// The app's words are not in its files: /texts/<lang>.json carries the "app."
// keys of internal/i18n and the names of the time zones, one file per
// language.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/asterfield-dev/maply/internal/i18n"
	"github.com/asterfield-dev/maply/internal/round"
)

//go:generate go run gen_land.go -step 4 -o app/land.js
//go:generate go run gen_profland.go -step 2 -o app/profland.js

//go:embed app
var embedded embed.FS

// TileHost serves the vector tiles and the map glyphs.
const TileHost = "https://tiles.openfreemap.org"

// CSP names every host the page may reach, so a script that starts calling
// somewhere new fails in the browser before it ships. MapLibre runs its
// workers from blob: URLs; style attributes come from innerHTML templates. The
// RTL text plugin compiles WebAssembly, which 'wasm-unsafe-eval' allows without
// allowing eval.
const CSP = "default-src 'none'; " +
	"script-src 'self' 'wasm-unsafe-eval' https://telegram.org; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; " +
	"font-src 'self'; " +
	"connect-src 'self' " + TileHost + "; " +
	"worker-src blob:; child-src blob:; " +
	"base-uri 'none'; form-action 'none'; " +
	// Only Telegram's web clients frame the app: a page elsewhere cannot lay
	// it under its own buttons and have the guess pressed through.
	"frame-ancestors 'self' https://web.telegram.org https://*.telegram.org"

var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".woff2": "font/woff2",
	".txt":   "text/plain; charset=utf-8",
	".json":  "application/json; charset=utf-8",
}

type file struct {
	data  []byte
	etag  string
	ctype string
	// immutable files sit under a versioned vendor path and never change.
	immutable bool
}

type handler struct {
	files  map[string]file
	meta   MetaFunc
	silent func(r *http.Request) bool
	// base is the site's address without a slash at the end, or empty.
	base string
}

// Meta is what a link to one of Pages shows before it is opened: the title,
// the line under it and the picture, as Open Graph tags in index.html.
type Meta struct {
	Title, Description string
	// URL is the page's own address and Image its picture's, both absolute.
	URL, Image     string
	ImageW, ImageH int
	// NoIndex asks search engines to stay away: a person's profile.
	NoIndex bool
}

// MetaFunc gives the Meta of the page at path, or false for the plain page.
type MetaFunc func(r *http.Request, path string) (Meta, bool)

// Pages are the addresses the app draws itself. The server answers each with
// index.html, and router.js picks the screen from the path: "/" is the menu
// and "/today" the day. "*" stands for one path segment: a day, a party code,
// a player. A screen that needs a new address adds it here.
var Pages = []string{"/today", "/days", "/days/*", "/top", "/me", "/play", "/party/*", "/p/*", "/u/*"}

// segment is what "*" in Pages matches: short, and nothing a file name or a
// path trick could need.
var segment = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// isPage says whether a cleaned path is one of Pages.
func isPage(name string) bool {
	got := strings.Split(strings.TrimPrefix(name, "/"), "/")
	for _, p := range Pages {
		want := strings.Split(strings.TrimPrefix(p, "/"), "/")
		if len(want) != len(got) {
			continue
		}
		ok := true
		for i, w := range want {
			if w == "*" {
				ok = ok && segment.MatchString(got[i])
			} else {
				ok = ok && w == got[i]
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// Handler serves the app at the root: "/" and every address in Pages is
// index.html, anything else not in the embedded tree is a 404.
func Handler() (http.Handler, error) { return HandlerWithMeta("", nil, nil) }

// HandlerWithMeta is Handler with the link previews of the pages meta knows.
// Every page names itself by its address under appURL, whatever name it was
// asked by; an empty appURL names nothing. A page whose request is silent
// begins with silent.js; nil is never.
func HandlerWithMeta(appURL string, meta MetaFunc, silent func(r *http.Request) bool) (http.Handler, error) {
	root, err := fs.Sub(embedded, "app")
	if err != nil {
		return nil, err
	}
	h := &handler{files: map[string]file{}, meta: meta, silent: silent, base: strings.TrimRight(appURL, "/")}
	err = fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		h.add("/"+name, data, strings.HasPrefix(name, "vendor/"))
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, lang := range i18n.Codes() {
		data, err := Texts(lang)
		if err != nil {
			return nil, err
		}
		h.add("/texts/"+lang+".json", data, false)
	}
	// Cloudflare caches .js and .css and tells browsers to keep them for
	// hours, whatever Cache-Control says; index.html it does not cache. So
	// index.html names each of the app's own files with its hash: a deploy is
	// never a new page on an old script.
	if idx, ok := h.files["/index.html"]; ok {
		data := localRef.ReplaceAllFunc(idx.data, func(m []byte) []byte {
			sm := localRef.FindSubmatch(m)
			f, ok := h.files["/"+strings.TrimPrefix(string(sm[2]), "/")]
			if !ok || f.immutable {
				return m
			}
			return []byte(string(sm[1]) + `="` + string(sm[2]) + "?v=" + strings.Trim(f.etag, `"`) + `"`)
		})
		h.add("/index.html", data, false)
	}
	// A browser asks for /favicon.ico on a page that names no icon, the
	// privacy page's too.
	if f, ok := h.files["/icon/maply-32.png"]; ok {
		h.files["/favicon.ico"] = f
	}
	return h, nil
}

// localRef is a script, stylesheet or icon index.html loads from the
// service. The page is served on every address in Pages, so it names them
// from the root.
var localRef = regexp.MustCompile(`(src|href)="([^":?#]+\.(?:js|css|svg|png))"`)

// silentRef is the line of index.html that stands for silent.js.
var silentRef = regexp.MustCompile(`<link rel="silent" href="([^"]+)">`)

// index is index.html at page, "/" or one of Pages, with the page's own
// address. Search engines take it for the page's one address, and ready.js
// sends a browser there that came by a name maply had before. Who is not to be
// signed in by itself gets the page without a byte of that: nobody waits for
// it in vain. No cache mixes the two up, as a page is asked for again each
// time, by its ETag.
func (h *handler) index(r *http.Request, page string) file {
	f := h.files["/index.html"]
	if h.silent != nil && h.silent(r) {
		f = made(silentRef.ReplaceAll(f.data, []byte(`<script src="$1"></script>`)), f.ctype)
	}
	if h.base == "" {
		return f
	}
	return withHead(f, `<link rel="canonical" href="`+html.EscapeString(h.base+page)+`">`)
}

// personPage is index.html for a player's page, /u/<username> or the old
// /p/<slug>: kept out of search engines, with the player's picture for a
// link's preview, which needs an absolute address. api is the picture's
// path under /api; key is a path segment isPage accepted.
func (h *handler) personPage(f file, api, key string) file {
	meta := `<meta name="robots" content="noindex, nofollow">`
	if h.base != "" {
		meta += `<meta property="og:image" content="` + html.EscapeString(h.base+"/api/"+api+"/"+key) + `/card.png">` +
			`<meta name="twitter:card" content="summary_large_image">`
	}
	return withHead(f, meta)
}

// withHead is f with tags at the end of its head.
func withHead(f file, tags string) file {
	return made(bytes.Replace(f.data, []byte("</head>"), []byte(tags+"</head>"), 1), f.ctype)
}

// made is a file of data, with the ETag of it.
func made(data []byte, ctype string) file {
	sum := sha256.Sum256(data)
	return file{data: data, etag: `"` + hex.EncodeToString(sum[:12]) + `"`, ctype: ctype}
}

func (h *handler) add(name string, data []byte, immutable bool) {
	ctype, ok := contentTypes[path.Ext(name)]
	if !ok {
		ctype = "application/octet-stream"
	}
	f := made(data, ctype)
	f.immutable = immutable
	h.files[name] = f
}

// Texts is what the app reads in lang: its strings without the "app." prefix,
// the units the bot writes distances with, and the name of every zone a chat
// can be in.
func Texts(lang string) ([]byte, error) {
	t := map[string]string{}
	for key, text := range i18n.WithPrefix(lang, "app.") {
		t[strings.TrimPrefix(key, "app.")] = text
	}
	for key, text := range i18n.WithPrefix(lang, "unit.") {
		t[key] = text
	}
	zones := map[string]string{}
	for _, name := range round.ZoneChoices {
		zones[name] = i18n.T(lang, "zone."+name)
	}
	return json.Marshal(map[string]any{"lang": lang, "t": t, "zone": zones})
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	page := path.Clean(r.URL.Path)
	app := isPage(page)
	if app && h.meta != nil {
		if m, ok := h.meta(r, page); ok {
			// The preview's words follow the reader's language.
			w.Header().Set("Vary", "Accept-Language")
			if m.NoIndex {
				w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			}
			h.serve(w, r, withMeta(h.index(r, page), m))
			return
		}
	}
	f, ok := h.files[page]
	if page == "/" || app {
		f, ok = h.index(r, page), true
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	for _, kind := range []string{"p", "u"} {
		if key, ok := strings.CutPrefix(page, "/"+kind+"/"); ok && app {
			f = h.personPage(f, kind, key)
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
	}
	h.serve(w, r, f)
}

// withMeta is index.html with m's tags at the end of its head. The page
// itself is the same: the router draws it from the address.
func withMeta(idx file, m Meta) file {
	var b strings.Builder
	tag := func(attr, key, value string) {
		if value != "" {
			b.WriteString(`<meta ` + attr + `="` + key + `" content="` + html.EscapeString(value) + `">` + "\n")
		}
	}
	tag("property", "og:type", "website")
	tag("property", "og:site_name", "maply")
	tag("property", "og:title", m.Title)
	tag("property", "og:description", m.Description)
	tag("property", "og:url", m.URL)
	tag("property", "og:image", m.Image)
	if m.Image != "" && m.ImageW > 0 {
		tag("property", "og:image:width", strconv.Itoa(m.ImageW))
		tag("property", "og:image:height", strconv.Itoa(m.ImageH))
	}
	tag("name", "twitter:card", "summary_large_image")
	tag("name", "description", m.Description)
	if m.NoIndex {
		tag("name", "robots", "noindex, nofollow")
	}
	return withHead(idx, b.String())
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request, f file) {
	hd := w.Header()
	hd.Set("Content-Type", f.ctype)
	hd.Set("Content-Security-Policy", CSP)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	// The site is only ever HTTPS behind Cloudflare. Without subdomains: it
	// has none.
	hd.Set("Strict-Transport-Security", "max-age=31536000")
	hd.Set("ETag", f.etag)
	if f.immutable {
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		// The app changes with every deploy: revalidate, and let the ETag
		// turn an unchanged file into a 304.
		hd.Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.data))
}
