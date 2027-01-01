// SPDX-License-Identifier: Apache-2.0
package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asterfield-dev/tg"
)

// The Asterfield account signs people in for maply (migration 033). It gives
// each person a number for maply alone, their sub, and says which Telegrams
// and Googles they have there. maply keeps its own accounts and finds the
// person's by these.
//
// Two accounts of one person become one, by the rules of a link on the site:
// site players move, an open day keeps its earliest answer, a closed day is
// never rewritten. Only two accounts that each have a Telegram stay apart. A
// Telegram is a player with a game of its own in the bot, and two players are
// never made one.
//
// What a person has in Asterfield opens their account here and nobody
// else's. A Telegram or a Google belongs to one person there at a time, so
// whoever brings one has it, and who was said to have it before has it no
// more, whether maply was told so or not. With the way in goes everybody who
// stood on it alone: a sub that came to an account by a Google is out of it
// when that Google is, with its browsers.

// ViaAsterfield is the via of a session that came of an Asterfield sign-in.
const ViaAsterfield = "asterfield"

// eventMemory is how long the id of an event is kept: Asterfield sends one
// for seven days.
const eventMemory = 8 * 24 * time.Hour

// outMemory is how long a sign-out is kept, for an ID token from before it,
// which is good for ten minutes. One of everything is kept for eventMemory
// while the person is in maply: what they join to their account after it may
// have browsers from before it.
const outMemory = time.Hour

// AsterfieldPerson is what the Asterfield account says of a person.
type AsterfieldPerson struct {
	Sub string
	// TelegramIDs are their Telegrams there, the main one first.
	TelegramIDs []int64
	// GoogleSubs are their Googles' numbers there. nil is not told, which
	// leaves what was told before; empty is none.
	GoogleSubs []string
	// Version is higher after every change of these, 0 when it is not said.
	Version int64
}

func (p AsterfieldPerson) valid() bool {
	if p.Sub == "" || len(p.Sub) > 255 {
		return false
	}
	for _, id := range p.TelegramIDs {
		if id <= 0 {
			return false
		}
	}
	for _, g := range p.GoogleSubs {
		if g == "" || len(g) > 255 {
			return false
		}
	}
	return true
}

func mainOf(ids []int64) int64 {
	if len(ids) == 0 {
		return 0
	}
	return ids[0]
}

// AsterfieldResult is what a sign-in did besides finding the account.
type AsterfieldResult struct {
	// Created: the person was new to maply.
	Created bool
	// Merged: two accounts of the person are one now.
	Merged bool
}

// ErrSignedOut is a sign-in that somebody signed out of since: the sign-out
// came while it was on its way.
var ErrSignedOut = errors.New("signed out since the sign-in")

// ErrStaysOut is a silent sign-in of somebody who signed out of maply on every
// device since they signed in to Asterfield in that browser.
var ErrStaysOut = errors.New("signed out everywhere since")

// errMoved is a link that changed between reading it and locking its
// account: the whole transaction starts over.
var errMoved = errors.New("the asterfield link moved")

// again reports whether a transaction lost a race and may win the next time.
func again(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, errMoved) || errors.As(err, &pgErr) && (pgErr.Code == "23505" || pgErr.Code == "40P01")
}

// retried runs f in a transaction, again when it lost a race.
func (s *Store) retried(ctx context.Context, f func(tx pgx.Tx) error) error {
	var err error
	for range 4 {
		if err = pgx.BeginFunc(ctx, s.pool, f); err == nil || !again(err) {
			return err
		}
	}
	return err
}

// AsterfieldSignIn is a sign-in through the Asterfield account.
type AsterfieldSignIn struct {
	AsterfieldPerson
	// SID is the browser's session there, and At when the sign-in was, by the
	// clock of Asterfield.
	SID string
	At  time.Time
	// Silent is a sign-in nobody asked for, and Since when the person signed
	// in to Asterfield in this browser.
	Silent bool
	Since  time.Time
}

// SignInAsterfield finds the account of the person, or makes one: the account
// that has their sub, else the one with their main Telegram, else one with a
// Google of theirs. A new account takes in guest, as with SignIn. The main
// Telegram has to be in core already. A silent one that is ErrStaysOut changes
// nothing.
func (s *Store) SignInAsterfield(ctx context.Context, in AsterfieldSignIn, guest string, rules Rules) (Account, AsterfieldResult, error) {
	if !in.valid() || len(in.TelegramIDs) == 0 && len(in.GoogleSubs) == 0 {
		return Account{}, AsterfieldResult{}, errors.New("sign in: invalid asterfield person")
	}
	var acc Account
	var res AsterfieldResult
	err := s.retried(ctx, func(tx pgx.Tx) error {
		if err := lockAsterfield(ctx, tx); err != nil {
			return err
		}
		if err := stillIn(ctx, tx, in.Sub, in.SID, in.At); err != nil {
			return err
		}
		if l, _, err := linkOf(ctx, tx, in.Sub); err != nil {
			return err
		} else if l.version > in.Version {
			// What they had when they signed in is not what they have now. The
			// next sign-in says what that is.
			return ErrSignedOut
		}
		var err error
		if acc, res, err = s.place(ctx, tx, in.AsterfieldPerson, guest, rules); err != nil || !in.Silent {
			return err
		}
		var out bool
		if err := tx.QueryRow(ctx, `SELECT COALESCE(signed_out_at >= $2, false) FROM account WHERE id = $1`, acc.ID, in.Since).Scan(&out); err != nil {
			return fmt.Errorf("asterfield: signed out everywhere: %w", err)
		}
		if out {
			return ErrStaysOut
		}
		return nil
	})
	if err != nil {
		return Account{}, AsterfieldResult{}, err
	}
	return acc, res, nil
}

// createAsterfieldSession is CreateSession for a browser that came through
// Asterfield. It opens the account the person is in now, and nothing when
// they were signed out or lost it after the sign-in.
func (s *Store) createAsterfieldSession(ctx context.Context, x Session) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockAsterfield(ctx, tx); err != nil {
			return err
		}
		if err := stillIn(ctx, tx, x.AsterfieldSub, x.AsterfieldSID, x.Created); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO session (token_hash, account_id, via, asterfield_sub, asterfield_sid, created_at, expires_at)
			SELECT $1, account_id, $3, sub, NULLIF($4, ''), $5, $6 FROM asterfield_link WHERE sub = $2`,
			x.Hash[:], x.AsterfieldSub, x.Via, x.AsterfieldSID, x.Created, x.Expires)
		if err != nil {
			return fmt.Errorf("create session: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrSignedOut
		}
		return nil
	})
}

// stillIn is ErrSignedOut when the person signed out of everything, or of the
// browser sid, at the time of this sign-in or after it. Asterfield counts
// whole seconds.
func stillIn(ctx context.Context, tx pgx.Tx, sub, sid string, at time.Time) error {
	var out bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM asterfield_out WHERE sub = $1 AND sid IN ('', $2) AND out_at >= $3)`,
		sub, sid, at.Truncate(time.Second)).Scan(&out); err != nil {
		return fmt.Errorf("asterfield: signed out: %w", err)
	}
	if out {
		return ErrSignedOut
	}
	return nil
}

// AsterfieldEventKind is what an event of the Asterfield account says.
type AsterfieldEventKind string

const (
	// AsterfieldSignOut is a sign-out, of everything or of one browser.
	AsterfieldSignOut AsterfieldEventKind = "sign_out"
	// AsterfieldDisconnected is a person who disconnected maply there. Should
	// they come back, it is with another sub.
	AsterfieldDisconnected AsterfieldEventKind = "disconnected"
	// AsterfieldIdentities brings their Telegrams and Googles as they are now.
	AsterfieldIdentities AsterfieldEventKind = "identities"
	// AsterfieldMerged says that the person From is this one now.
	AsterfieldMerged AsterfieldEventKind = "merged"
	// AsterfieldDeleted is a person who deleted their Asterfield account.
	AsterfieldDeleted AsterfieldEventKind = "deleted"
)

// AsterfieldEvent is one event, verified.
type AsterfieldEvent struct {
	// ID is its jti; the same one a second time does nothing.
	ID   string
	Kind AsterfieldEventKind
	// Person is who it is about, with their sign-ins for AsterfieldIdentities
	// and AsterfieldMerged, and with those they had for an AsterfieldSignOut
	// of everything.
	Person AsterfieldPerson
	// SID is the browser of an AsterfieldSignOut, empty for all of them.
	SID string
	// At is when it happened, by the clock of Asterfield.
	At time.Time
	// From is the other sub of AsterfieldMerged.
	From string
}

// ApplyAsterfield does what an event says, once. fresh is false for one done
// before. A person maply does not know changes nothing: they are looked up
// when they sign in.
func (s *Store) ApplyAsterfield(ctx context.Context, ev AsterfieldEvent, rules Rules) (fresh bool, err error) {
	if !ev.Person.valid() || ev.ID == "" || len(ev.ID) > 255 || len(ev.SID) > 255 {
		return false, errors.New("asterfield event: invalid")
	}
	sub := ev.Person.Sub
	if main := mainOf(ev.Person.TelegramIDs); (ev.Kind == AsterfieldIdentities || ev.Kind == AsterfieldMerged) && main != 0 {
		var linked bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM asterfield_link WHERE sub IN ($1, $2))`, sub, ev.From).Scan(&linked); err != nil {
			return false, fmt.Errorf("asterfield event: %w", err)
		} else if linked {
			if err := s.meetPerson(ctx, main); err != nil {
				return false, err
			}
		}
	}
	err = s.retried(ctx, func(tx pgx.Tx) error {
		if err := lockAsterfield(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO asterfield_event (jti) VALUES ($1) ON CONFLICT DO NOTHING`, ev.ID)
		if err != nil {
			return fmt.Errorf("asterfield event: %w", err)
		}
		if fresh = tag.RowsAffected() == 1; !fresh {
			return nil
		}
		switch ev.Kind {
		case AsterfieldSignOut:
			return signOut(ctx, tx, ev.Person, ev.SID, ev.At)
		case AsterfieldDisconnected, AsterfieldDeleted:
			if err := signOut(ctx, tx, ev.Person, "", ev.At); err != nil {
				return err
			}
			return s.forget(ctx, tx, sub, rules)
		case AsterfieldMerged:
			return s.mergeSubs(ctx, tx, ev.Person, ev.From, ev.At, rules)
		case AsterfieldIdentities:
			// An older one that comes last says nothing new, and would put the
			// person back to where they were.
			if l, linked, err := linkOf(ctx, tx, sub); err != nil || !linked || l.version > ev.Person.Version {
				return err
			}
			_, _, err := s.place(ctx, tx, ev.Person, "", rules)
			return err
		}
		return fmt.Errorf("asterfield event: unknown kind %q", ev.Kind)
	})
	return fresh && err == nil, err
}

// meetPerson makes sure core and maply know a Telegram person of whom an
// event gives the number alone: with the names core has, never blank ones.
func (s *Store) meetPerson(ctx context.Context, userID int64) error {
	u := tg.User{ID: userID}
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(username, ''), COALESCE(first_name, ''), is_bot FROM core.person WHERE telegram_user_id = $1`, userID).
		Scan(&u.Username, &u.FirstName, &u.IsBot)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("meet person: %w", err)
	}
	return s.TouchPerson(ctx, u)
}

// lockAsterfield makes what comes of Asterfield happen one after the other:
// one person's sign-in takes a Google away from another, and a sign-out must
// not miss the session being written. Each takes a few milliseconds.
func lockAsterfield(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('maply.asterfield', 0))`); err != nil {
		return fmt.Errorf("asterfield: lock: %w", err)
	}
	return nil
}

// asterfieldLink is a person of Asterfield in an account of maply, with the
// Telegrams and the Googles they were last said to have there.
type asterfieldLink struct {
	account  string
	telegram []int64
	google   []string
	// takenBy is the sub that has now what this one was said to have, since
	// maply last heard of this one.
	takenBy string
	version int64
}

func linkOf(ctx context.Context, q querier, sub string) (asterfieldLink, bool, error) {
	var l asterfieldLink
	err := q.QueryRow(ctx, `SELECT account_id::text, telegram_ids, google_subs, COALESCE(taken_by, ''), version FROM asterfield_link WHERE sub = $1`, sub).
		Scan(&l.account, &l.telegram, &l.google, &l.takenBy, &l.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return asterfieldLink{}, false, nil
	}
	if err != nil {
		return asterfieldLink{}, false, fmt.Errorf("asterfield link: %w", err)
	}
	return l, true, nil
}

func setLink(ctx context.Context, tx pgx.Tx, sub, accountID string, telegram []int64, google []string, version int64) error {
	if telegram == nil {
		telegram = []int64{}
	}
	if google == nil {
		google = []string{}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO asterfield_link (sub, account_id, telegram_ids, google_subs, version) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (sub) DO UPDATE SET account_id = EXCLUDED.account_id, telegram_ids = EXCLUDED.telegram_ids,
		       google_subs = EXCLUDED.google_subs, taken_by = NULL, version = EXCLUDED.version, told_at = now()`, sub, accountID, telegram, google, version); err != nil {
		return fmt.Errorf("asterfield link: %w", err)
	}
	// The browsers this person signed in with are where the person is now.
	if _, err := tx.Exec(ctx, `UPDATE session SET account_id = $2 WHERE asterfield_sub = $1 AND account_id <> $2`, sub, accountID); err != nil {
		return fmt.Errorf("asterfield link: sessions: %w", err)
	}
	return nil
}

// signOut ends the sessions the person began at the time at or before it: of
// one browser with a sid, else all of them, those from before the Asterfield
// account too, in the account they are in and in those of their other
// Telegrams: of the ones maply knows of, and of the ones p had when it
// happened, which may be gone since. The time is kept for a sign-in that is on
// its way.
func signOut(ctx context.Context, tx pgx.Tx, p AsterfieldPerson, sid string, at time.Time) error {
	sub := p.Sub
	if _, err := tx.Exec(ctx, `
		INSERT INTO asterfield_out (sub, sid, out_at) VALUES ($1, $2, $3)
		ON CONFLICT (sub, sid) DO UPDATE SET out_at = GREATEST(asterfield_out.out_at, EXCLUDED.out_at), received_at = now()`, sub, sid, at); err != nil {
		return fmt.Errorf("asterfield: sign out: %w", err)
	}
	if sid != "" {
		if _, err := tx.Exec(ctx, `DELETE FROM session WHERE asterfield_sub = $1 AND asterfield_sid = $2 AND date_trunc('second', created_at) <= $3`, sub, sid, at); err != nil {
			return fmt.Errorf("asterfield: sign out: sessions: %w", err)
		}
		return nil
	}
	const theirs = ` (SELECT a.id FROM account a JOIN asterfield_link l
		ON l.account_id = a.id OR a.telegram_user_id = ANY(l.telegram_ids) OR a.google_sub = ANY(l.google_subs) WHERE l.sub = $1
		UNION ALL SELECT id FROM account WHERE telegram_user_id = ANY($3::bigint[]) OR google_sub = ANY($4::text[]))`
	if _, err := tx.Exec(ctx, `DELETE FROM session WHERE (asterfield_sub = $1 OR account_id IN`+theirs+`) AND date_trunc('second', created_at) <= $2`, sub, at, p.TelegramIDs, p.GoogleSubs); err != nil {
		return fmt.Errorf("asterfield: sign out: sessions: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM link_ticket WHERE account_id IN`+theirs+` AND date_trunc('second', created_at) <= $2`, sub, at, p.TelegramIDs, p.GoogleSubs); err != nil {
		return fmt.Errorf("asterfield: sign out: tickets: %w", err)
	}
	return nil
}

// forget drops a person who is not in Asterfield any more, or not in maply
// through it. From now on maply does not hear what they remove there, so the
// Googles it has from there go, where the account has a Telegram to come back
// by. An account with nothing but a Google keeps it, or its game would be
// lost. A Telegram stays in any case: it is the player of the bot, whoever
// has it plays as that one there too.
func (s *Store) forget(ctx context.Context, tx pgx.Tx, sub string, rules Rules) error {
	l, ok, err := linkOf(ctx, tx, sub)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM session WHERE asterfield_sub = $1`, sub); err != nil {
		return fmt.Errorf("asterfield: forget: sessions: %w", err)
	}
	if !ok {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE account SET google_sub = NULL WHERE google_sub = ANY($1) AND telegram_user_id IS NOT NULL`, l.google); err != nil {
		return fmt.Errorf("asterfield: forget: google: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM asterfield_link WHERE sub = $1`, sub); err != nil {
		return fmt.Errorf("asterfield: forget: %w", err)
	}
	heir, ok, err := linkOf(ctx, tx, l.takenBy)
	if err != nil || !ok || heir.account == l.account {
		return err
	}
	// Somebody else has what this one had, and maply took it for a change of
	// hands. It was none: they left and were back before the news of it, and
	// what they had waits in an account without a way in.
	both, err := lockAccounts(ctx, tx, `a.id = ANY($1::uuid[])`, []string{l.account, heir.account})
	if err != nil || len(both) != 2 {
		return err
	}
	base, left := both[0], both[1]
	if base.ID != heir.account {
		base, left = left, base
	}
	if left.TelegramUserID != 0 || left.GoogleSub != "" {
		return nil
	}
	if err := s.takeIn(ctx, tx, base, left); err != nil {
		return err
	}
	if err := s.unifyNames(ctx, tx, base.ID); err != nil {
		return err
	}
	return s.settle(ctx, tx, base.ID, rules)
}

func lockAccounts(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]*Account, error) {
	// In the order of their ids, as every other change of two accounts.
	rows, err := tx.Query(ctx, `SELECT `+accountColumns+` FROM account a WHERE `+where+` ORDER BY a.id FOR UPDATE`, args...)
	if err != nil {
		return nil, fmt.Errorf("asterfield: lock accounts: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*Account, error) {
		a, err := scanAccount(row)
		return &a, err
	})
	if err != nil {
		return nil, fmt.Errorf("asterfield: lock accounts: %w", err)
	}
	return list, nil
}

// playsInTelegram reports whether maply has met the Telegram person as a
// player: in a chat, by an answer or in free play.
func playsInTelegram(ctx context.Context, tx pgx.Tx, userID int64) (bool, error) {
	var plays bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM guess WHERE user_id = $1)
		    OR EXISTS (SELECT 1 FROM free_member WHERE user_id = $1)
		    OR EXISTS (SELECT 1 FROM core.maply_presence WHERE telegram_user_id = $1)`, userID).Scan(&plays)
	if err != nil {
		return false, fmt.Errorf("asterfield: plays: %w", err)
	}
	return plays, nil
}

// place finds the account of the person, or makes one, and gives it the
// sign-ins they have in Asterfield. The caller holds the lock.
func (s *Store) place(ctx context.Context, tx pgx.Tx, p AsterfieldPerson, guest string, rules Rules) (acc Account, res AsterfieldResult, err error) {
	link, linked, err := linkOf(ctx, tx, p.Sub)
	if err != nil {
		return acc, res, err
	}
	main, google := mainOf(p.TelegramIDs), p.GoogleSubs
	if google == nil {
		google = slices.Concat([]string{}, link.google)
	}
	all, err := lockAccounts(ctx, tx, `a.id = $1::uuid OR a.telegram_user_id = $2 OR a.google_sub = ANY($3::text[])`,
		nullUUID(link.account), main, slices.Concat(google, link.google))
	if err != nil {
		return acc, res, err
	}
	if now, ok, err := linkOf(ctx, tx, p.Sub); err != nil {
		return acc, res, err
	} else if ok != linked || now.account != link.account {
		return acc, res, errMoved
	}

	// What they have removed since opens nothing any more.
	for _, x := range all {
		if err := dropSignIns(ctx, tx, x,
			x.ID == link.account && slices.Contains(link.telegram, x.TelegramUserID) && !slices.Contains(p.TelegramIDs, x.TelegramUserID),
			slices.Contains(link.google, x.GoogleSub) && !slices.Contains(google, x.GoogleSub)); err != nil {
			return acc, res, err
		}
	}
	touched, err := takeFromOthers(ctx, tx, p.Sub, link.account, main, google, all)
	if err != nil {
		return acc, res, err
	}

	var bySub, byTelegram, held *Account
	owner := map[string]*Account{}
	for _, x := range all {
		if linked && x.ID == link.account {
			bySub = x
		}
		if main != 0 && x.TelegramUserID == main {
			byTelegram = x
		}
		if x.GoogleSub != "" {
			owner[x.GoogleSub] = x
		}
	}
	for _, g := range google {
		if held == nil {
			held = owner[g]
		}
	}
	if bySub != nil && !staysIn(bySub, p.TelegramIDs, google) {
		// What they came to this account by is gone, and what it has left is
		// not theirs.
		bySub = nil
		if len(p.TelegramIDs) == 0 && len(google) == 0 {
			return acc, res, s.forget(ctx, tx, p.Sub, rules)
		}
	}

	var base *Account
	switch {
	case bySub == nil && byTelegram != nil:
		base = byTelegram
	case bySub == nil:
		base = held
		if main != 0 && held != nil && held.TelegramUserID != 0 {
			// The Google leads to an account that is another Telegram's.
			// Somebody who plays in the bot is known by their Telegram
			// without an account on the site, and is that player here too.
			plays, err := playsInTelegram(ctx, tx, main)
			if err != nil {
				return acc, res, err
			}
			if plays {
				base = nil
			}
		}
	case bySub.TelegramUserID != 0 && (main == 0 || main == bySub.TelegramUserID || main == mainOf(link.telegram)):
		// Nothing about the player changed. The account's Telegram may be
		// one Asterfield does not have, linked on the site before.
		base = bySub
	case main != 0 && byTelegram != nil:
		base = byTelegram
	case main != 0 && bySub.TelegramUserID != 0:
		// Another Telegram is the main one now, and maply has no account of
		// it: it gets its own. The one before stays the first Telegram's.
	default:
		base = bySub
	}

	// Their Googles are theirs, and lead to no other player.
	for _, g := range google {
		if x := owner[g]; x != nil && x != base && x.TelegramUserID != 0 {
			if err := dropSignIns(ctx, tx, x, false, true); err != nil {
				return acc, res, err
			}
			touched = append(touched, x.ID)
			delete(owner, g)
		}
	}
	changed := false
	if base == nil {
		base = &Account{ID: newUUID()}
		col, key := "telegram_user_id", any(main)
		if main == 0 {
			col, key = "google_sub", google[0]
		}
		if _, err := tx.Exec(ctx, `INSERT INTO account (id, `+col+`) VALUES ($1, $2)`, base.ID, key); err != nil {
			return acc, res, fmt.Errorf("asterfield: new account: %w", err)
		}
		if main != 0 {
			base.TelegramUserID = main
		} else {
			base.GoogleSub = google[0]
		}
		if uuidShape(guest) {
			if _, err := s.adopt(ctx, tx, base.ID, guest); err != nil {
				return acc, res, err
			}
		}
		res.Created, changed = true, true
	}
	if base.TelegramUserID == 0 && main != 0 {
		if err := setSignIns(ctx, tx, base, main, base.GoogleSub); err != nil {
			return acc, res, err
		}
		if err := s.mergePersona(ctx, tx, base.ID, main); err != nil {
			return acc, res, err
		}
		changed = true
	}
	// Their other accounts come in, but for one that is another player.
	from := []*Account{bySub}
	for _, g := range google {
		from = append(from, owner[g])
	}
	for i, x := range from {
		if x == nil || x == base || x.TelegramUserID != 0 || slices.Contains(from[:i], x) {
			continue
		}
		if err := s.takeIn(ctx, tx, base, x); err != nil {
			return acc, res, err
		}
		res.Merged, changed = true, true
	}
	if base.GoogleSub == "" && len(google) > 0 {
		if err := setSignIns(ctx, tx, base, base.TelegramUserID, google[0]); err != nil {
			return acc, res, err
		}
	}
	if err := setLink(ctx, tx, p.Sub, base.ID, p.TelegramIDs, google, p.Version); err != nil {
		return acc, res, err
	}
	if err := dropStrangers(ctx, tx, p.Sub, append(touched, base.ID)...); err != nil {
		return acc, res, err
	}
	// The account may have taken in another one since they signed out of
	// everything, with browsers from before that.
	if _, err := tx.Exec(ctx, `DELETE FROM session s USING asterfield_out o
		WHERE o.sub = $1 AND o.sid = '' AND s.account_id = $2 AND date_trunc('second', s.created_at) <= o.out_at`, p.Sub, base.ID); err != nil {
		return acc, res, fmt.Errorf("asterfield: signed out before: %w", err)
	}
	if changed {
		if err := s.unifyNames(ctx, tx, base.ID); err != nil {
			return acc, res, err
		}
		if err := s.settle(ctx, tx, base.ID, rules); err != nil {
			return acc, res, err
		}
	}
	acc, _, err = s.accountWhere(ctx, tx, `a.id = $1::uuid`, base.ID, false)
	return acc, res, err
}

// staysIn reports whether the person keeps the account they were in: it is of
// a Telegram or a Google they have, or has room for one. An account where
// both places are somebody else's now is not theirs.
func staysIn(x *Account, telegrams []int64, googles []string) bool {
	return x.TelegramUserID == 0 && x.GoogleSub == "" ||
		slices.Contains(telegrams, x.TelegramUserID) || slices.Contains(googles, x.GoogleSub) ||
		x.TelegramUserID == 0 && len(telegrams) > 0 || x.GoogleSub == "" && len(googles) > 0
}

// takeFromOthers ends what other people of Asterfield were said to have and
// this one has now: it opens their accounts no more. Their own account of
// these is theirs still, whatever it has left, until Asterfield says what they
// have instead. It gives the accounts that lost something.
func takeFromOthers(ctx context.Context, tx pgx.Tx, sub, own string, main int64, google []string, all []*Account) ([]string, error) {
	rows, err := tx.Query(ctx, `
		UPDATE asterfield_link SET taken_by = $1, telegram_ids = array_remove(telegram_ids, $2),
		       google_subs = ARRAY(SELECT g FROM unnest(google_subs) WITH ORDINALITY AS u(g, n) WHERE g <> ALL($3::text[]) ORDER BY n)
		 WHERE sub <> $1 AND (telegram_ids @> ARRAY[$2::bigint] OR google_subs && $3::text[])
		RETURNING account_id::text`, sub, main, google)
	if err != nil {
		return nil, fmt.Errorf("asterfield: take over: %w", err)
	}
	from, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("asterfield: take over: %w", err)
	}
	for _, x := range all {
		if x.ID == own || !slices.Contains(from, x.ID) {
			continue
		}
		if err := dropSignIns(ctx, tx, x, main != 0 && x.TelegramUserID == main, slices.Contains(google, x.GoogleSub)); err != nil {
			return nil, err
		}
	}
	return from, nil
}

// dropStrangers takes out of the accounts every other person of Asterfield
// who has no sign-in of them any more, with their browsers. An account
// without any sign-in waits for the person it has.
func dropStrangers(ctx context.Context, tx pgx.Tx, but string, accounts ...string) error {
	rows, err := tx.Query(ctx, `
		DELETE FROM asterfield_link l USING account a
		 WHERE a.id = l.account_id AND a.id = ANY($1::uuid[]) AND l.sub <> $2
		   AND (a.telegram_user_id IS NOT NULL OR a.google_sub IS NOT NULL)
		   AND (a.telegram_user_id = ANY(l.telegram_ids)) IS NOT TRUE
		   AND (a.google_sub = ANY(l.google_subs)) IS NOT TRUE
		RETURNING l.sub`, accounts, but)
	if err != nil {
		return fmt.Errorf("asterfield: strangers: %w", err)
	}
	gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("asterfield: strangers: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM session WHERE asterfield_sub = ANY($1)`, gone); err != nil {
		return fmt.Errorf("asterfield: strangers: sessions: %w", err)
	}
	return nil
}

// dropSignIns takes a sign-in, or both, away from the account: as with an
// unlink on the site, the sessions it opened here end, and the account's
// tickets.
func dropSignIns(ctx context.Context, tx pgx.Tx, x *Account, telegram, google bool) error {
	for kind, gone := range map[string]bool{KindTelegram: telegram, KindGoogle: google} {
		if !gone {
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM session WHERE account_id = $1 AND via = $2`, x.ID, kind); err != nil {
			return fmt.Errorf("asterfield: unlink: sessions: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM link_ticket WHERE account_id = $1`, x.ID); err != nil {
			return fmt.Errorf("asterfield: unlink: tickets: %w", err)
		}
	}
	id, sub := x.TelegramUserID, x.GoogleSub
	if telegram {
		id = 0
	}
	if google {
		sub = ""
	}
	return setSignIns(ctx, tx, x, id, sub)
}

func setSignIns(ctx context.Context, tx pgx.Tx, x *Account, telegram int64, google string) error {
	if telegram == x.TelegramUserID && google == x.GoogleSub {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE account SET telegram_user_id = NULLIF($2::bigint, 0), google_sub = NULLIF($3::text, '') WHERE id = $1`, x.ID, telegram, google); err != nil {
		return fmt.Errorf("asterfield: sign-ins: %w", err)
	}
	x.TelegramUserID, x.GoogleSub = telegram, google
	return nil
}

// takeIn makes x, an account without a Telegram, part of base. Its browsers
// stay signed in: the person is the same one. Those a sign-out was for are
// the caller's.
func (s *Store) takeIn(ctx context.Context, tx pgx.Tx, base, x *Account) error {
	if err := s.absorb(ctx, tx, base.ID, base.TelegramUserID, *x); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE session SET account_id = $1 WHERE account_id = $2`, base.ID, x.ID); err != nil {
		return fmt.Errorf("asterfield: move sessions: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM account WHERE id = $1`, x.ID); err != nil {
		return fmt.Errorf("asterfield: drop merged account: %w", err)
	}
	return nil
}

// AsterfieldHas reports whether the sign-in of kind is for the person to
// remove in Asterfield and not here. A Telegram is when anybody has it there:
// it is the player the account is of. A Google is when the one who asks has
// it there, by their sub or by the account's Telegram. Somebody else's is a
// stranger's way in, and a Google no one has there is from before.
func (s *Store) AsterfieldHas(ctx context.Context, accountID, kind, sub string) (bool, error) {
	var has bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM asterfield_link l JOIN account a ON a.id = l.account_id
		 WHERE a.id = $1::uuid AND CASE WHEN $2 = 'telegram' THEN a.telegram_user_id = ANY(l.telegram_ids)
		       ELSE a.google_sub = ANY(l.google_subs) AND (l.sub = $3 OR a.telegram_user_id = ANY(l.telegram_ids)) END)`,
		nullUUID(accountID), kind, sub).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("asterfield: has: %w", err)
	}
	return has, nil
}

// mergeSubs makes the person from the person p: two Asterfield accounts are
// one, and p is the one that stays, with the sign-ins there are now. Their maply accounts become one too,
// unless each has a Telegram: then the other one is that Telegram's as before.
// What from had and p does not is gone since: maply may have heard of that
// first. Joining signs the person out of both. Of p Asterfield says so in an event
// of its own; the browsers of from end here, or they would be in the joined
// account when that event came first.
func (s *Store) mergeSubs(ctx context.Context, tx pgx.Tx, p AsterfieldPerson, from string, at time.Time, rules Rules) error {
	sub := p.Sub
	if from == "" || len(from) > 255 {
		return errors.New("asterfield event: merged from nobody")
	}
	if from == sub {
		return nil
	}
	if err := signOut(ctx, tx, AsterfieldPerson{Sub: from}, "", at); err != nil {
		return err
	}
	b, ok, err := linkOf(ctx, tx, from)
	if err != nil || !ok {
		return err
	}
	a, ok, err := linkOf(ctx, tx, sub)
	if err != nil {
		return err
	}
	account, telegram, google := b.account, slices.Clone(b.telegram), slices.Clone(b.google)
	if ok {
		if account, telegram, google, err = s.mergeLinks(ctx, tx, a, b, rules); err != nil {
			return err
		}
	}
	// A browser of from that began later is one of sub.
	if _, err := tx.Exec(ctx, `UPDATE session SET asterfield_sub = $1 WHERE asterfield_sub = $2`, sub, from); err != nil {
		return fmt.Errorf("asterfield: merge sessions: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM asterfield_link WHERE sub = $1`, from); err != nil {
		return fmt.Errorf("asterfield: merge: %w", err)
	}
	if err := setLink(ctx, tx, sub, account, telegram, google, max(a.version, b.version)); err != nil {
		return err
	}
	if err := dropStrangers(ctx, tx, sub, account); err != nil {
		return err
	}
	if a.version > p.Version {
		p = AsterfieldPerson{Sub: sub, TelegramIDs: a.telegram, GoogleSubs: a.google, Version: a.version}
	}
	_, _, err = s.place(ctx, tx, p, "", rules)
	return err
}

func (s *Store) mergeLinks(ctx context.Context, tx pgx.Tx, a, b asterfieldLink, rules Rules) (account string, telegram []int64, google []string, err error) {
	telegram, google = slices.Clone(a.telegram), slices.Clone(a.google)
	for _, t := range b.telegram {
		if !slices.Contains(telegram, t) {
			telegram = append(telegram, t)
		}
	}
	for _, g := range b.google {
		if !slices.Contains(google, g) {
			google = append(google, g)
		}
	}
	if a.account == b.account {
		return a.account, telegram, google, nil
	}
	both, err := lockAccounts(ctx, tx, `a.id = ANY($1::uuid[])`, []string{a.account, b.account})
	if err != nil {
		return "", nil, nil, err
	}
	if len(both) != 2 {
		return "", nil, nil, errMoved
	}
	base, other := both[0], both[1]
	if base.ID != a.account {
		base, other = other, base
	}
	if base.TelegramUserID != 0 && other.TelegramUserID != 0 {
		return a.account, telegram, google, nil
	}
	if other.TelegramUserID != 0 {
		base, other = other, base
	}
	if err := s.takeIn(ctx, tx, base, other); err != nil {
		return "", nil, nil, err
	}
	if base.GoogleSub == "" && other.GoogleSub != "" {
		if err := setSignIns(ctx, tx, base, base.TelegramUserID, other.GoogleSub); err != nil {
			return "", nil, nil, err
		}
	}
	if err := s.unifyNames(ctx, tx, base.ID); err != nil {
		return "", nil, nil, err
	}
	if err := s.settle(ctx, tx, base.ID, rules); err != nil {
		return "", nil, nil, err
	}
	return base.ID, telegram, google, nil
}
