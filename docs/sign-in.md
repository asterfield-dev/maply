# Sign-in on the site: the owner's setup

The site signs people in with Telegram or Google through maply's own server
(`internal/account`). Both providers need a client registered by the owner of
@maplyin_bot and of a Google Cloud project. Until a provider's two keys are
in `.env`, its button on the site is greyed out and the rest of the site
works as before. The product side is in
[`design.md`](design.md), under "Accounts on the site".

With `ASTERFIELD_ISSUER` set the site has one way in instead, the
[Asterfield account](#6-the-asterfield-account), and people connect Telegram
and Google there. Keep the four keys below in `.env` all the same: they are
the way back. Both clients were registered for `maply.ws04.cc`. Add the new
address to them before maply moves there, as sections 1 and 2 say: without it
their buttons lead to an error on the day `ASTERFIELD_ISSUER` has to go.

The addresses below are for production, `APP_URL=https://maply.asterfield.dev`.
A test bot on another address registers its own.

## 1. Telegram: BotFather

1. Open @BotFather's Mini App (the Open button in its chat), pick
   @maplyin_bot, then Bot Settings, then Web Login (Telegram's own guide
   names it so; some versions of the Mini App call it Login Widget).
2. Under Redirect URIs add the callback, exactly:
   `https://maply.asterfield.dev/auth/telegram/callback`. Telegram sends the
   browser back only to an address on this list. Older versions of the page
   call the list Allowed URLs.
3. Leave Trusted Origins and Native Login empty. maply's server exchanges the
   code with Telegram itself, so no browser asks Telegram for a token, and
   there is no native app.
4. If the page has an Advanced section, keep the signing algorithm at
   **RS256**. maply accepts RS256 only.
5. Copy the Client ID, which is the bot's numeric id, and the Client Secret.
   Revoke makes a new secret and stops the old one.

maply asks Telegram for `openid profile`: the id, the name and the username.
It does not ask for the phone number or for permission to write to the
person (`telegram:bot_access`); the site has a button to the bot for the
daily post instead.

## 2. Google: Google Cloud

In the [Google Cloud console](https://console.cloud.google.com/), create a
project named `maply` and open Google Auth Platform.

1. **Branding**
   - App name: `maply`
   - User support email: the owner's address
   - App home page: `https://maply.asterfield.dev/`
   - Privacy policy: `https://maply.asterfield.dev/privacy`
   - Authorized domain: `asterfield.dev`
   - A logo is optional. Adding one starts a review, so add it together with
     brand verification below.
2. **Audience**: User type **External**, then **Publish app**. With `openid`
   alone there is no scope review and no 100-user limit, which apply to
   sensitive and restricted scopes only.
3. **Data access**: add no scopes. maply asks for `openid` only, so Google
   gives it a permanent account number (`sub`) and no address, name or photo.
4. **Clients**: Create client, type **Web application**.
   - Authorized redirect URI: `https://maply.asterfield.dev/auth/google/callback`
   - Authorized JavaScript origins: none. The sign-in runs on the server.
   - Copy the Client ID and the Client Secret.

## 3. Google: brand verification

Without it, Google's sign-in screen names the domain and not the app. It is
optional.

1. In [Search Console](https://search.google.com/search-console) add the
   domain property `asterfield.dev`, signed in as the account that owns the Cloud
   project.
2. Search Console gives a TXT record. Add it in Cloudflare, in the DNS of
   `asterfield.dev`, and press Verify.
3. Back in Google Auth Platform, Branding, submit the brand for verification.
   It needs the public home page and the privacy page above, both on
   `asterfield.dev`.

## 4. The keys

Add the four keys to the `.env` next to the production compose file on ws04,
where `TELEGRAM_BOT_TOKEN` is:

```sh
TELEGRAM_LOGIN_CLIENT_ID=
TELEGRAM_LOGIN_CLIENT_SECRET=
GOOGLE_CLIENT_ID=
GOOGLE_CLIENT_SECRET=
```

Each pair goes together, and both need `APP_URL` to be the address
registered above. The service refuses to start with half a pair, and logs
`site sign-in` with which providers are on, never the keys. The secrets stay
in `.env` and nowhere else; `.env.example` has the names only.

## 5. Check it

1. Open `https://maply.asterfield.dev/`, press Sign in, then Telegram. The browser
   comes back signed in, and the menu under the avatar shows the name.
2. On the accounts page, link Google. Sign out, then sign in with Google: it
   is the same account.
3. In the Mini App, open the days, then Accounts, then link Google. The phone's
   browser opens and names the Telegram account before going to Google.
4. Answer today on the site while signed in with Telegram. The bot's Mini App
   shows the same answer and refuses a second.

Before the first deploy with sign-in, apply core migration 021
(`core.touch_person`): a Telegram sign-in records the person with it, without
a chat, so nobody is put on the morning post by signing in.

## 6. The Asterfield account

One account for everything of Asterfield, with a server and a site of its own
(`asterfield-dev/account`; the contract is its `docs/design.md`). maply is one
of its services: it asks for `openid telegram google` and gets the person's
number for maply (`sub`), the ids of their Telegrams with the main one first
and its name, and the account numbers of their Googles. No mail address and no
phone number.

### Set it up

1. In the account's list of services, `clients.json`, maply has the redirect
   address `https://maply.asterfield.dev/auth/asterfield/callback` and the
   events' address `https://maply.asterfield.dev/auth/asterfield/events`. Its
   `url` is `APP_URL`: after a sign-out the account sends nobody anywhere else. Its
   secret is made on the account's side.
   `curl 'https://account.asterfield.dev/oauth/authorize?client_id=maply'` tells
   whether the account has it: "This is not an address of the service." is yes,
   "No service of ours is called this." is no.
2. Add to maply's `.env`:

   ```sh
   ASTERFIELD_ISSUER=https://account.asterfield.dev
   ASTERFIELD_CLIENT_ID=maply
   ASTERFIELD_CLIENT_SECRET=
   ```

   `ASTERFIELD_CLIENT_SECRET_FILE` names a file with the secret instead. The
   issuer is what the account's own `/.well-known/openid-configuration` says
   in `issuer`. With an issuer and without an id, a secret or `APP_URL` the
   service refuses to start.
3. Restart. The log's `site sign-in` line says `asterfield=true`.

To go back, take `ASTERFIELD_ISSUER` away and restart; the other lines may
stay. The two buttons are back, everybody keeps their account, and nobody is
signed out. An account whose second Google came from the Asterfield account
opens with either Google then. The two buttons work at the addresses their
clients are registered for, and nowhere else.

### What changes for people

- Nobody is signed out by the change. A session from before lasts its 90 days.
  What signs everybody out of the site once is the move to another address in
  the same release ([`releases.md`](releases.md#the-move-to-maplyasterfielddev)):
  a cookie stays at the name it was set by.
- "Sign in" is one button to the account. The accounts page leads there
  instead of linking and unlinking; signing out on every device and deleting
  the maply account stay maply's. The Mini App's accounts page opens the
  account in the phone's browser.
- The Mini App needs no ticket for Google any more: the person signs in to
  the account with Telegram and connects Google there. `/api/account/ticket`
  and the old link buttons answer with the account's address, so a page opened
  before works, and a ticket or a sign-in under way comes to its end.
- A Telegram or Google that was linked in maply and that the account does not
  know is the first thing on the accounts page, on a white plate with "Unlink".
  The account could not remove it, and it would stay a way in. What the
  account does know is removed there: here the answer is `409 moved`.

### Signing in by itself

Whoever is signed in to one site of Asterfield is signed in to maply when they
open it, without a button. The contract for every service is in the account's
`docs/design.md`, "Signing in by itself"; this is maply's side.

The account marks a browser somebody is signed in to it in with the cookie
`asterfield=1` for the domain above it. maply's server sees it, and gives a
page with it `silent.js` as its first script, unless the browser has a session
or signed out of maply. Everybody else gets the page as it always was, byte for
byte: nobody waits to hear that there is nothing to do.

`silent.js` goes to `/auth/asterfield/start?silent=1&return_to=…` and stays when

- the page is in Telegram, or in a frame,
- it went within the last hour (`maply.silent` in `localStorage`), or the time
  cannot be written there: this is what keeps it from going round in a circle.
  `account.js` takes the time away when somebody is in, so whoever signs out on
  framy and in again within the hour is let in here too,
- the address brings the result of a sign-in or a ticket, which are to be read
  first, or is longer than `return_to` may be.

The game waits while it is gone. What it loads goes on loading beside that, and
is there from the cache after the way back.

The server sends the browser on with `prompt=none`. It sends it straight back,
when somebody is signed in, when they signed out of maply, also from another
browser, and when `<issuer>/healthz` does not answer 200 within two seconds.
That question goes out once for all who come within two seconds.

- **The way back** is the same path, query and fragment. Whatever went wrong,
  the page is as it was and nothing is said. The log has it:
  `intent=silent result=asks` is a person the account has to ask something, and
  nothing is wrong then.
- **A guest's answers** are treated as after a press: a new account takes them
  in, one that was there asks "Add N answers from this browser?".
- **It has a cookie of its own**, `__Host-maply_silent_…`, one for each. A page
  that opens in another tab leaves a sign-in the person is in the middle of
  alone. It has a limit of its own too, 60 a minute for one network.
- **A session that ended elsewhere** is found out by `/api/me` and not before.
  The page goes then, before the game begins: who signed out on framy and in
  again is let in here too.

### Signing out

- "Sign out" and "Sign out on every device" end maply's sessions, then send
  the browser through the account's `/oauth/end_session` and back to maply.
  The next person at a shared computer is not one press from the account.
- When the account cannot be reached within three seconds, the person is out
  of maply all the same, and a dialog says that the account is still open in
  this browser, with a link to it.
- The account knows whose browser it is by the ID token of the sign-in
  (`id_token_hint`). maply does not store it: the browser keeps it in the
  cookie `__Secure-maply_hint`, out of reach of scripts and sent to
  `/auth/logout` alone. A session from before the account has none, and its
  sign-out ends in maply.
- After a sign-out the next sign-in asks who it is (`prompt=login`), in case
  the browser never got to the account, and until then the page does not sign
  anybody in by itself.
- "Sign out on every device" and "Delete account" hold in the other browsers,
  where the account may still be open. maply keeps the hashes of the sessions
  they ended until each would have run out (`session_put_out`, nothing of who it
  was), and a browser that comes with one of those cookies is not let in by
  itself, nor does it make a new account for the one that was deleted. It is
  then as out as the one the button was pressed in, and "Sign in" lets it in.
- A browser that had no session here then has no such cookie. For "Sign out on
  every device" maply keeps when it was (`account.signed_out_at`), and does not
  let in by itself a browser whose sign-in at the account is from before that
  (`auth_time`). Of a deleted account nothing is kept to know its person by: a
  browser they never opened maply in, or whose session had ended before, makes
  a new account, as for anybody who comes for the first time.

### Whose account it is

By the `sub`, then by the main Telegram, then by a Google, else a new one. So
everybody who had an account finds it. Who plays in the bot has no account
until they sign in on the site; if their Google leads to an account of another
Telegram, they get an account of their own Telegram and not that one.

When the Telegram and the Google of one person were two accounts here, they
become one at that sign-in, by the rules of a link (`design.md`, "Merging"): a
closed day is never rewritten. Two accounts that each have a Telegram are
never joined. The main Telegram's is opened, the other stays as it is, and
making that Telegram the main one in the account opens it.

A way in that was removed opens nothing. A Telegram or a Google is one
person's at a time:

- Whoever brings it has it. The `sub` that had it before loses it at once,
  also when its event is late or never comes.
- A `sub` stays in an account only while one of the account's ways in is its
  own. Otherwise it is let go of and its sessions end.
- The Googles of a person are ways into their own account and into nobody
  else's.
- An account whose last way in was removed stays and waits for its `sub`.

### When maply is disconnected or the Asterfield account deleted

Both end every session of the person, of the Telegrams and Googles maply was
told of, and make maply forget the `sub`. A
person who connects again is another `sub`, so what is theirs has to be found
by a Telegram or a Google:

- The Googles go when the maply account has a Telegram. It opens by the
  Telegram then, and a Google that somebody else has or gets later opens
  nothing.
- When a Google is the only way in, that one stays, or the person would lose
  the game for good. It also means that whoever has this Google later is let
  in to it. Who wants nothing left deletes the maply account.
- The Telegram stays. It is the player of the bot: whoever has that Telegram
  plays as that player in every chat already, so taking it off the site's
  account would protect nothing and lose the site's games.

Until the event comes, maply does not know that somebody has left. A person
who is back under the new `sub` before that plays on in a new account, and
gets the old one with the event.

### Events

The account posts a signed token to `/auth/asterfield/events` when something
happens outside of a sign-in, and again for seven days until the answer is 200
or 204. Each is done once, by its `jti`, which is kept for eight days.

| Event | What maply does |
|:--|:--|
| signed out (`backchannel-logout`) | ends every session of the person that began not later than `toe`, those of a Telegram or Google sign-in from before too: of what maply knows they have, and of what the event names. That is what they had when it happened, and maply may have heard already that some of it is gone |
| the same with a `sid` | ends the sessions that came of that one browser's session in the account |
| the same with `"disconnected": true` | maply was disconnected, as above |
| another set of Telegrams, or another main one (`identities-changed`) | the account follows: what was removed there is unlinked here as on the site, and with another main Telegram the person plays as that one |
| two Asterfield accounts became one (`account-merged`) | their two accounts here become one by the rules above, with the Telegrams and Googles the event names. When maply was told something newer before, that holds, and what was removed since comes back by no merge. The account signs the person out of both: the browsers of the other one end with this event, those of the one that stays with the sign-out beside it, whichever comes first |
| the Asterfield account is deleted (`account-deleted`) | as above. The maply account stays until the person deletes it |

`identities_version` says which of two things the account said of a person is the
newer. maply keeps the last one with the link: an older event changes nothing,
and an older ID token comes back with "expired", as the next one is right.

`toe` is when it happened. maply keeps the last one of each person for an hour
and opens no session with an ID token from before it: a sign-in that a
sign-out overtook comes back with "expired". Of somebody in maply it is kept
for eight days: an account that joins theirs in that time brings no browser
from before it. An event older than one already done closes nothing. A session
that began after `toe` stays. `"own": true` beside a `sid` says that the person
signed out in that browser themselves, and is the same for maply.

A token that is not the account's, not for maply, older than five minutes or
not an event gets 400. An event with a good signature that maply does not know
gets 204, and nothing happens. 503 means "later": the account's keys could not
be read, the database is away, or `ASTERFIELD_ISSUER` is not set. So with the
setting away for longer than seven days, what happened meanwhile is lost: who
signed out everywhere then is still signed in here. Before the setting comes
back after such a time, or when it is taken away for good, end every session
that could be one of them:

```sql
-- whoever has an Asterfield account, in all their browsers
DELETE FROM maply.session s USING maply.asterfield_link l WHERE s.account_id = l.account_id;
```

Only tokens that are refused count against the limit, 60 a minute for one
network, and more of them get 429. A good event is taken whatever else came
from its network. A token with a key maply does not know makes it fetch the
account's keys again, once in two seconds at most.

### Limits on a sign-in

A sign-in that was begun comes back once, whatever it comes back with. One
network may have five codes refused a minute. Over everybody there is no limit
for a minute, or made-up codes from many networks would close the sign-in to
all: the account tells them from good ones itself. At most 32 codes are on
their way to the account at once. The next ones wait, for three seconds at
most, and then the sign-in is "unavailable".

### When the account's server is down

Nobody signs in anew: the button asks the account first, for two seconds at
most, and comes back with "Sign-in is unavailable right now". The site opens for everybody: nobody is sent to an account that does not
answer. Everybody signed in plays on, as maply asks the account nothing between
sign-ins. Events wait on the account's side.

### When the account's signing key was stolen

Whoever has it can sign in as anybody. The whole order is in the account's
`docs/run.md`; maply's part is this. Stop maply before the account gets its new
key: a running maply still takes the key it has read. While it is stopped, end
every session that came through the account:

```sql
DELETE FROM maply.session WHERE via = 'asterfield';
```

Start it when the account runs again. Everybody signs in once more.

### Check it

1. Sign in on the site. An account from before opens with its days and name.
2. Sign out on the site, then open the account: it asks to sign in too.
3. Sign in on framy and open the site: it says "Signed in", and no page of the
   account was shown. Sign out of maply, sign in on framy, open the site: it
   shows "Sign in". With the site open in two browsers, delete the account in
   one: the other shows "Sign in" after a reload.
4. Sign in again, and sign out everywhere else in the account from another
   browser: the site shows "Sign in" after a reload.
5. Remove a Google in the account. It opens nothing of yours in maply.
6. In the Mini App, open Accounts: the button opens the account in the
   phone's browser.

On a computer, `docs/dev-stand.md` has the whole of it with made-up people.
