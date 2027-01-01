// SPDX-License-Identifier: Apache-2.0
package account

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/asterfield-dev/maply/internal/db"
)

// Signing in by itself (docs/sign-in.md): whoever is signed in to one site of
// Asterfield is signed in here too, without a button. The page asks for it
// (web/app/silent.js), and whatever comes of it nobody hears of it but the one
// who is signed in by it: the person asked for nothing.

// MarkCookie is the Asterfield account's word, for every site beside it, that
// somebody is signed in there in this browser. It says nothing of who.
const MarkCookie = "asterfield"

const (
	// readyWait is how long a person waits for the Asterfield account before
	// they get the page as it is.
	readyWait = 2 * time.Second
	// readyFor is how long one answer of it is everybody's.
	readyFor = 2 * time.Second
)

// Silent reports whether the page of this request should try to sign its
// visitor in by itself: somebody is signed in to Asterfield in the browser,
// and nobody here. What only the page sees it looks at itself.
func (s *Service) Silent(r *http.Request) bool {
	_, here := sessionHash(r)
	return !here && s.couldEnter(r)
}

// couldEnter reports whether Asterfield may let this browser in by itself: it
// says that somebody is signed in, and they did not sign out here. After that
// it is to ask who it is, and nobody is there to answer.
func (s *Service) couldEnter(r *http.Request) bool {
	if s.cfg.Asterfield == nil {
		return false
	}
	_, out := r.Cookie(OutCookie)
	mark, err := r.Cookie(MarkCookie)
	return err == nil && mark.Value == "1" && out != nil
}

// maySilently is for a silent sign-in about to begin. Without the last
// question a browser would stand before an error of the Asterfield account in
// place of a site that works.
func (s *Service) maySilently(w http.ResponseWriter, r *http.Request) bool {
	return s.cfg.Asterfield != nil && !s.viewerOf(r).SignedIn() && s.couldEnter(r) && !s.putOut(w, r) && s.ready.ask(r.Context())
}

// putOut reports whether the person put this browser out from another one, by
// "Sign out on every device" or by deleting the account. It is as out as that
// one from now on. In doubt it is: the button is still there.
func (s *Service) putOut(w http.ResponseWriter, r *http.Request) bool {
	h, ok := sessionHash(r)
	if !ok {
		return false
	}
	out, err := s.cfg.Store.PutOut(r.Context(), h)
	if err != nil {
		s.log.Error("look up how a session ended", "error", errClass(err))
		return true
	}
	if out {
		s.markOut(w)
	}
	return out
}

// silentBack is where the request of a silent sign-in came from, when it is
// one.
func (s *Service) silentBack(r *http.Request) (string, bool) {
	if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/auth/"+db.ViaAsterfield+"/") {
		return "", false
	}
	if strings.HasSuffix(r.URL.Path, "/start") {
		q := r.URL.Query()
		return safeReturnTo(q.Get("return_to")), q.Get("silent") == "1"
	}
	f, _ := s.readFlow(r)
	return safeReturnTo(f.ReturnTo), f.silent()
}

// once asks something that takes a while one time for everybody. Whoever comes
// within keep of an answer gets that one, and whoever comes while it is on its
// way waits for it: however many pages open at a time, one request goes out.
type once struct {
	get        func(ctx context.Context) bool
	wait, keep time.Duration
	now        func() time.Time

	mu   sync.Mutex
	yes  bool
	at   time.Time
	busy chan struct{}
}

func (o *once) ask(ctx context.Context) bool {
	o.mu.Lock()
	if o.busy == nil {
		if age := o.now().Sub(o.at); !o.at.IsZero() && age >= 0 && age < o.keep {
			defer o.mu.Unlock()
			return o.yes
		}
		o.busy = make(chan struct{})
		// The answer is not only for who asked first: it comes also when they
		// have left.
		go o.fetch(context.WithoutCancel(ctx), o.busy)
	}
	busy := o.busy
	o.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, o.wait)
	defer cancel()
	select {
	case <-busy:
	case <-ctx.Done():
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.yes
}

func (o *once) fetch(ctx context.Context, done chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, o.wait)
	defer cancel()
	yes := o.get(ctx)
	o.mu.Lock()
	o.yes, o.at, o.busy = yes, o.now(), nil
	o.mu.Unlock()
	close(done)
}
