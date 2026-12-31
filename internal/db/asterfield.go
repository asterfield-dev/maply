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

// ViaAsterfield is the via of a session that came of an Asterfield sign-in.
const ViaAsterfield = "asterfield"

// eventMemory is how long the id of an event is kept: Asterfield sends one
// for seven days.
const eventMemory = 8 * 24 * time.Hour

// AsterfieldPerson is what the Asterfield account says of a person.
type AsterfieldPerson struct {
	Sub string
	// TelegramIDs are their Telegrams there, the main one first.
	TelegramIDs []int64
	// GoogleSubs are their Googles' numbers there. nil is not told, which
	// leaves what was told before; empty is none.
	GoogleSubs []string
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

// SignInAsterfield finds the account of the person, or makes one: the account
// that has their sub, else the one with their main Telegram, else one with a
// Google of theirs. A new account takes in guest, as with SignIn. The main
// Telegram has to be in core already.
func (s *Store) SignInAsterfield(ctx context.Context, p AsterfieldPerson, guest string, rules Rules) (Account, AsterfieldResult, error) {
	if !p.valid() || len(p.TelegramIDs) == 0 && len(p.GoogleSubs) == 0 {
		return Account{}, AsterfieldResult{}, errors.New("sign in: invalid asterfield person")
	}
	var acc Account
	var res AsterfieldResult
	err := s.retried(ctx, func(tx pgx.Tx) error {
		if err := lockSubs(ctx, tx, p.Sub); err != nil {
			return err
		}
		var err error
		acc, res, err = s.place(ctx, tx, p, guest, rules)
		return err
	})
	if err != nil {
		return Account{}, AsterfieldResult{}, err
	}
	return acc, res, nil
}

// AsterfieldEventKind is what an event of the Asterfield account says.
type AsterfieldEventKind string

const (
	// AsterfieldSignOut ends the sessions that came of the person's sign-ins.
	AsterfieldSignOut AsterfieldEventKind = "sign_out"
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
	// Person is who it is about, with their sign-ins for AsterfieldIdentities.
	Person AsterfieldPerson
	// From is the other sub of AsterfieldMerged.
	From string
}

// ApplyAsterfield does what an event says, once. fresh is false for one done
// before. A person maply does not know changes nothing: they are looked up
// when they sign in.
func (s *Store) ApplyAsterfield(ctx context.Context, ev AsterfieldEvent, rules Rules) (fresh bool, err error) {
	if !ev.Person.valid() || ev.ID == "" || len(ev.ID) > 255 {
		return false, errors.New("asterfield event: invalid")
	}
	sub := ev.Person.Sub
	if main := mainOf(ev.Person.TelegramIDs); ev.Kind == AsterfieldIdentities && main != 0 {
		if _, linked, err := linkOf(ctx, s.pool, sub); err != nil {
			return false, err
		} else if linked {
			if err := s.meetPerson(ctx, main); err != nil {
				return false, err
			}
		}
	}
	err = s.retried(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO asterfield_event (jti) VALUES ($1) ON CONFLICT DO NOTHING`, ev.ID)
		if err != nil {
			return fmt.Errorf("asterfield event: %w", err)
		}
		if fresh = tag.RowsAffected() == 1; !fresh {
			return nil
		}
		switch ev.Kind {
		case AsterfieldSignOut:
			return endAsterfieldSessions(ctx, tx, sub)
		case AsterfieldDeleted:
			return forgetSub(ctx, tx, sub)
		case AsterfieldMerged:
			return s.mergeSubs(ctx, tx, sub, ev.From, rules)
		case AsterfieldIdentities:
			if err := lockSubs(ctx, tx, sub); err != nil {
				return err
			}
			if _, linked, err := linkOf(ctx, tx, sub); err != nil || !linked {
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

// lockSubs makes the changes about these people wait for each other, in one
// order whoever comes first.
func lockSubs(ctx context.Context, tx pgx.Tx, subs ...string) error {
	slices.Sort(subs)
	for _, sub := range subs {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('maply.asterfield.' || $1::text, 0))`, sub); err != nil {
			return fmt.Errorf("asterfield: lock: %w", err)
		}
	}
	return nil
}

type asterfieldLink struct {
	account  string
	telegram []int64
	google   []string
}

func linkOf(ctx context.Context, q querier, sub string) (asterfieldLink, bool, error) {
	var l asterfieldLink
	err := q.QueryRow(ctx, `SELECT account_id::text, telegram_ids, google_subs FROM asterfield_link WHERE sub = $1`, sub).
		Scan(&l.account, &l.telegram, &l.google)
	if errors.Is(err, pgx.ErrNoRows) {
		return asterfieldLink{}, false, nil
	}
	if err != nil {
		return asterfieldLink{}, false, fmt.Errorf("asterfield link: %w", err)
	}
	return l, true, nil
}

func setLink(ctx context.Context, tx pgx.Tx, sub, accountID string, telegram []int64, google []string) error {
	if telegram == nil {
		telegram = []int64{}
	}
	if google == nil {
		google = []string{}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO asterfield_link (sub, account_id, telegram_ids, google_subs) VALUES ($1, $2, $3, $4)
		ON CONFLICT (sub) DO UPDATE SET account_id = EXCLUDED.account_id, telegram_ids = EXCLUDED.telegram_ids,
		       google_subs = EXCLUDED.google_subs, told_at = now()`, sub, accountID, telegram, google); err != nil {
		return fmt.Errorf("asterfield link: %w", err)
	}
	// The browsers this person signed in with are where the person is now.
	if _, err := tx.Exec(ctx, `UPDATE session SET account_id = $2 WHERE asterfield_sub = $1 AND account_id <> $2`, sub, accountID); err != nil {
		return fmt.Errorf("asterfield link: sessions: %w", err)
	}
	return nil
}

func endAsterfieldSessions(ctx context.Context, tx pgx.Tx, sub string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM session WHERE asterfield_sub = $1`, sub); err != nil {
		return fmt.Errorf("asterfield: end sessions: %w", err)
	}
	return nil
}

// forgetSub drops the person's sub and the sessions it opened. The account
// and its own sign-ins stay: who has them comes back to it.
func forgetSub(ctx context.Context, tx pgx.Tx, sub string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM asterfield_link WHERE sub = $1`, sub); err != nil {
		return fmt.Errorf("asterfield: forget: %w", err)
	}
	return endAsterfieldSessions(ctx, tx, sub)
}

// seat is a locked account the person may belong to, and which of its
// sign-ins they have removed in Asterfield since.
type seat struct {
	Account
	dropTelegram, dropGoogle bool
}

func (x *seat) telegram() int64 {
	if x.dropTelegram {
		return 0
	}
	return x.TelegramUserID
}

func (x *seat) google() string {
	if x.dropGoogle {
		return ""
	}
	return x.GoogleSub
}

func (s *Store) lockSeats(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]*seat, error) {
	// In the order of their ids, as every other change of two accounts.
	rows, err := tx.Query(ctx, `SELECT `+accountColumns+` FROM account a WHERE `+where+` ORDER BY a.id FOR UPDATE`, args...)
	if err != nil {
		return nil, fmt.Errorf("asterfield: lock accounts: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*seat, error) {
		a, err := scanAccount(row)
		return &seat{Account: a}, err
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
// sign-ins they have in Asterfield. The caller holds the lock of the sub.
func (s *Store) place(ctx context.Context, tx pgx.Tx, p AsterfieldPerson, guest string, rules Rules) (acc Account, res AsterfieldResult, err error) {
	link, linked, err := linkOf(ctx, tx, p.Sub)
	if err != nil {
		return acc, res, err
	}
	main, google := mainOf(p.TelegramIDs), p.GoogleSubs
	if google == nil {
		google = link.google
	}
	seats, err := s.lockSeats(ctx, tx, `a.id = $1::uuid OR a.telegram_user_id = $2 OR a.google_sub = ANY($3::text[])`, nullUUID(link.account), main, google)
	if err != nil {
		return acc, res, err
	}
	if now, ok, err := linkOf(ctx, tx, p.Sub); err != nil {
		return acc, res, err
	} else if ok != linked || now.account != link.account {
		return acc, res, errMoved
	}
	var bySub, byTelegram *seat
	owner := map[string]*seat{}
	for _, x := range seats {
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
	if bySub != nil {
		if t := bySub.TelegramUserID; t != 0 && slices.Contains(link.telegram, t) && !slices.Contains(p.TelegramIDs, t) {
			bySub.dropTelegram = true
		}
		if g := bySub.GoogleSub; g != "" && slices.Contains(link.google, g) && !slices.Contains(google, g) {
			bySub.dropGoogle = true
		}
	}
	// A Google of theirs that no account has, and an account that has one.
	free, held := "", (*seat)(nil)
	for _, g := range google {
		if x := owner[g]; x == nil && free == "" {
			free = g
		} else if x != nil && held == nil {
			held = x
		}
	}

	var base *seat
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
	case bySub.telegram() != 0 && (main == 0 || main == bySub.telegram() || main == mainOf(link.telegram)):
		// Nothing about the player changed. The account's Telegram may be
		// one Asterfield does not have, linked on the site before.
		base = bySub
	case main != 0 && byTelegram != nil:
		base = byTelegram
	case main != 0 && bySub.telegram() != 0:
		// Another Telegram is the main one now, and maply has no account of
		// it: it gets its own. The one before stays the first Telegram's.
	case main != 0 || bySub.google() != "" || free != "":
		base = bySub
	case held != nil:
		base = held
	default:
		// They removed the one sign-in maply knew, and what they have left was
		// not told. The account stays with that sign-in, and they are looked
		// up anew when they come back.
		return acc, res, forgetSub(ctx, tx, p.Sub)
	}

	if bySub != nil {
		if err := dropSignIns(ctx, tx, bySub); err != nil {
			return acc, res, err
		}
	}
	changed := false
	if base == nil {
		base = &seat{Account: Account{ID: newUUID()}}
		col, key := "telegram_user_id", any(main)
		if main == 0 {
			col, key = "google_sub", free
		}
		if _, err := tx.Exec(ctx, `INSERT INTO account (id, `+col+`) VALUES ($1, $2)`, base.ID, key); err != nil {
			return acc, res, fmt.Errorf("asterfield: new account: %w", err)
		}
		if main != 0 {
			base.TelegramUserID = main
		} else {
			base.GoogleSub, free = free, ""
		}
		if uuidShape(guest) {
			if _, err := s.adopt(ctx, tx, base.ID, guest); err != nil {
				return acc, res, err
			}
		}
		res.Created, changed = true, true
	}
	telegram, number := base.telegram(), base.google()
	if telegram == 0 && main != 0 {
		telegram, changed = main, true
	}
	if number == "" {
		number = free
	}
	if err := setSignIns(ctx, tx, base, telegram, number); err != nil {
		return acc, res, err
	}
	if telegram != 0 && base.telegram() == 0 {
		if err := s.mergePersona(ctx, tx, base.ID, telegram); err != nil {
			return acc, res, err
		}
	}
	// Their other accounts come in, but for one that is another player.
	from := []*seat{bySub}
	for _, g := range google {
		from = append(from, owner[g])
	}
	for i, x := range from {
		if x == nil || x == base || x.telegram() != 0 || slices.Contains(from[:i], x) {
			continue
		}
		if err := s.takeIn(ctx, tx, base, telegram, x); err != nil {
			return acc, res, err
		}
		if number == "" && x.google() != "" {
			number = x.google()
			if err := setSignIns(ctx, tx, base, telegram, number); err != nil {
				return acc, res, err
			}
		}
		res.Merged, changed = true, true
	}
	if err := setLink(ctx, tx, p.Sub, base.ID, p.TelegramIDs, google); err != nil {
		return acc, res, err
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

// dropSignIns takes away what the person removed in Asterfield: as an unlink
// on the site did, the sessions that sign-in opened here end, and the
// account's tickets. An account left with neither is given another sign-in,
// or taken in, by the caller.
func dropSignIns(ctx context.Context, tx pgx.Tx, x *seat) error {
	for kind, gone := range map[string]bool{KindTelegram: x.dropTelegram, KindGoogle: x.dropGoogle} {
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
	if x.telegram() == 0 && x.google() == "" {
		return nil
	}
	return setSignIns(ctx, tx, x, x.telegram(), x.google())
}

func setSignIns(ctx context.Context, tx pgx.Tx, x *seat, telegram int64, google string) error {
	if telegram == x.TelegramUserID && google == x.GoogleSub {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE account SET telegram_user_id = NULLIF($2::bigint, 0), google_sub = NULLIF($3::text, '') WHERE id = $1`, x.ID, telegram, google); err != nil {
		return fmt.Errorf("asterfield: sign-ins: %w", err)
	}
	return nil
}

// takeIn makes x, an account without a Telegram, part of base. Its browsers
// stay signed in: the person is the same one.
func (s *Store) takeIn(ctx context.Context, tx pgx.Tx, base *seat, telegram int64, x *seat) error {
	if err := s.absorb(ctx, tx, base.ID, telegram, x.Account); err != nil {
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

// mergeSubs makes the person from the person sub: two Asterfield accounts are
// one, and sub is the one that stays. Their maply accounts become one too,
// unless each has a Telegram. Then the browsers go with sub, and the other
// account is that Telegram's as before.
func (s *Store) mergeSubs(ctx context.Context, tx pgx.Tx, sub, from string, rules Rules) error {
	if from == "" || len(from) > 255 {
		return errors.New("asterfield event: merged from nobody")
	}
	if from == sub {
		return nil
	}
	if err := lockSubs(ctx, tx, sub, from); err != nil {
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
	// The browsers of from are the browsers of sub now.
	if _, err := tx.Exec(ctx, `UPDATE session SET asterfield_sub = $1 WHERE asterfield_sub = $2`, sub, from); err != nil {
		return fmt.Errorf("asterfield: merge sessions: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM asterfield_link WHERE sub = $1`, from); err != nil {
		return fmt.Errorf("asterfield: merge: %w", err)
	}
	return setLink(ctx, tx, sub, account, telegram, google)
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
	seats, err := s.lockSeats(ctx, tx, `a.id = ANY($1::uuid[])`, []string{a.account, b.account})
	if err != nil {
		return "", nil, nil, err
	}
	if len(seats) != 2 {
		return "", nil, nil, errMoved
	}
	base, other := seats[0], seats[1]
	if base.ID != a.account {
		base, other = other, base
	}
	if base.TelegramUserID != 0 && other.TelegramUserID != 0 {
		return a.account, telegram, google, nil
	}
	if other.TelegramUserID != 0 {
		base, other = other, base
	}
	if err := s.takeIn(ctx, tx, base, base.TelegramUserID, other); err != nil {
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
