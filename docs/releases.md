# Release Process

Every Asterfield repository releases the same way. This document is identical in
all of them; only the verification section is specific to maply.

See [`versioning.md`](versioning.md) for what the numbers mean and why
pre-releases are tagged on `dev` and stable versions on `main`.

## The changelog is the release notes

`CHANGELOG.md` is the source of truth for history, and the release workflow reads
it directly: the GitHub Release body is the `## <tag>` section, copied verbatim.
There is no second place to write release notes, and no step where the two can
disagree.

Which means the changelog has to be written for somebody else to read:

- Put unreleased changes under `## Unreleased`, in the section that fits:
  `Added`, `Changed`, `Fixed`, `Removed`, `Security`, `Breaking`,
  `Known Limitations`.
- Record what matters to a user, an operator, or the next person deciding
  whether to upgrade. Not every refactor.
- Say what changed and why it mattered, concretely. "Fixed a bug" tells nobody
  anything.
- Call out anything an operator must act on (a new or renamed environment
  variable, a migration, a changed deployment assumption) explicitly, in its
  own entry.
- Exactly one `## Unreleased` section, always at the top. Two of them means the
  next release renames the wrong one.

## Publishing a pre-release

A pre-release is tagged on `dev`. Nothing merges anywhere.

1. Finish the work on `dev` and run the verification below.
2. Rename `## Unreleased` to the version, and open a fresh empty `## Unreleased`
   above it:

   ```text
   ## Unreleased

   ## v1.2.3-alpha.4 - 2026-09-09
   ```

3. Commit that on `dev` and push it.
4. Tag the pushed commit and push the tag:

   ```sh
   git tag -a v1.2.3-alpha.4 -m "v1.2.3-alpha.4"
   git push origin dev
   git push origin v1.2.3-alpha.4
   ```

The tag push runs `.github/workflows/release.yml`. It runs CI (`ci.yml`) on
the tagged commit first and publishes nothing unless it passed; then it
refuses the tag if it is not on `dev` or has no changelog section, builds and
publishes the image, adds its digest to the notes, and creates the GitHub
Release marked as a pre-release.

Then point the test bot at it. A pre-release nobody ran is a pre-release that
proved nothing.

## Publishing a stable release

A stable version is tagged on `main`, on the merge commit.

1. The version being promoted should already have been through at least one
   pre-release that actually ran somewhere. If it has not, say why in the
   changelog.
2. On `dev`, rename `## Unreleased` to the stable version and push.
3. Merge into `main` with a merge commit, so the tag has something to sit on:

   ```sh
   git checkout main
   git merge --no-ff dev
   git push origin main
   ```

4. Tag the merge commit and push the tag:

   ```sh
   git tag -a v1.2.3 -m "v1.2.3"
   git push origin v1.2.3
   ```

5. Deploy it, and check the running version says what it should.

## Publishing without CI

A pushed tag publishes only after CI passed on the tagged commit. When CI could
not run (an Actions outage, a spending limit) or failed for a reason that is not
the code, and the release cannot wait, publish the existing tag by hand:

```sh
gh workflow run release.yml -f tag=v1.2.3 -f reason="why CI is skipped"
```

That run skips CI and puts the reason at the top of the GitHub Release, so the
release itself says it was not checked.

## Rolling back

Do not retag and do not delete a published release. Roll back by deploying the
previous version (the images are pinned by digest, so the previous digest is
the whole rollback), and then publish a new patch that fixes what went wrong.

A version that was published is a fact about what existed. Rewriting it makes
every other record of it wrong.

## Deploying

The host is WS04. Every stack lives in `/opt/stacks/<stack>` and is driven by the
`ws04` CLI, which exists on the operator's machine and reaches the host over the
LAN. Nothing here is built on the host any more: a stack pulls the image the
release workflow published and runs that. If you find a `build:` section in a
production manifest, that is a bug, not a shortcut.

### One deploy

```sh
ws04 deploy maply --dry-run --yes    # prints what it would do, changes nothing
ws04 deploy maply --yes
```

`deploy` snapshots the stack's compose, env and image ids into
`/opt/stacks/.ws04/deploy-snapshots/maply/<timestamp>`, pulls, brings the stack
up, waits up to ninety seconds for the container to report healthy, and **rolls
back on its own** if it does not. The snapshot is kept either way.

### Pointing the stack at a version

The image is chosen by one variable in the stack's env file on the host, not by
anything in this repository:

```sh
MAPLY_IMAGE=ghcr.io/asterfield-dev/maply@sha256:<digest>
```

Pin the **digest**, not the tag. A tag can be moved; a digest names one build
that was tested, so a rollback is one line with nothing to rebuild, and
`docker inspect` on the running container answers which commit it came from. The
digest of a release is in its GitHub Release notes. To read it off the host that
will run it, pull the tag once and ask the daemon:

```sh
docker pull ghcr.io/asterfield-dev/maply:<tag>
docker inspect --format '{{index .RepoDigests 0}}' ghcr.io/asterfield-dev/maply:<tag>
```

That pull used to be mandatory, and it is worth saying why it no longer is,
because the reason was never the digest. Deploying straight to
`ghcr.io/asterfield-dev/maply@sha256:<digest>` answered `403` on a blob, and
pulling the tag first always cleared it.

The cause was the account doing the deploying. `ws04 deploy` runs as root, and
root's stored GHCR credential could not read the private package; the
pull-by-tag only worked because it was run as the login user, whose credential
can, which left the image in the shared local store for `up` to find. The
registry says which is which: asked for a manifest digest as if it were a blob,
an account that can read the package answers `404`, one that cannot answers
`403`. A `403` here is an access problem wearing a not-found costume.

So the fix is on the host, not in the recipe: make sure the account the deploy
runs as can read the package (`sudo docker login ghcr.io`), and pinning a digest
works on its own. Pulling the tag first is still a fine way to warm the layers.

Without a shell on the host, the API answers the same question:

```sh
gh api /orgs/asterfield-dev/packages/container/maply/versions \
  --jq '.[] | select(.metadata.container.tags[]? == "<tag>") | .name'
```

The variable has no default. An unset one stops the stack with a message naming
it, rather than quietly starting something else.

### Rolling back

Set `MAPLY_IMAGE` to the previous digest and deploy again. That is the whole
rollback: the images are still on the host, and nothing is rebuilt. Then publish
a patch that fixes what went wrong; never retag or delete the bad release.

### What this stack needs to exist

| | |
|:--|:--|
| Stack | `maply`, `/opt/stacks/maply` |
| Manifest | [`deploy/ws04/compose.yaml`](../deploy/ws04/compose.yaml) in this repository |
| Env file | `.env` on the host, never in git |
| Networks | `core_net` (core-postgres), the Cloudflare Tunnel network for `maply.asterfield.dev` |
| Volume | place images, rehosted without EXIF; backed up together with the database |

maply talks to Telegram's own `api.telegram.org`. It sends photos well under the
cloud limits and downloads nothing large, so by the rule in `core`'s
architecture document it does not need the self-hosted Bot API server.

The image volume is as much state as the database: a round whose picture is
gone cannot be shown again. Restore both from the same backup.

### Checking what is running

```sh
ws04 container list                    # health of everything
ws04 logs maply-bot --since 1h
# every container's log, those before the last deploy too
ws04 run journalctl CONTAINER_NAME=maply-bot --since -2d
ws04 container inspect maply-bot     # includes the image digest
```

The bot also reports its own version: from the About card in Telegram, and from
its health endpoint where it has one. Those two and `docker inspect` should
agree; if they do not, something was deployed by hand.

## The move to maply.asterfield.dev

Once, with the release that brings the Asterfield account: a session does not
move to another name, so people sign in again one time and not two. Delete this
section when `maply.ws04.cc` is gone.

Both names lead to the same container, and `APP_URL` alone says which one maply
calls its own: links, pictures, sign-ins, previews and `canonical`. Nothing but
the pages is redirected. What other programs and open pages ask for by the old
name gets its answer there.

### Three pages are not redirected

`/`, `/today` and `/play` are what the Mini App buttons of old messages open.
Since 20 July 2026 Telegram takes the methods of a Mini App only from the
address it opened ([Bot API changelog](https://core.telegram.org/bots/api-changelog)).
After a redirect the game would still load, but without Back, sharing, haptics
and the safe areas. So the old name answers these three, in Telegram the app
stays there and works, and a browser is sent on by `web/app/ready.js`. Only
a reload on another page of an app opened so goes to the new name, and it is
without them until it is opened again.

### In order

1. **The name** is in the Cloudflare Tunnel already: `maply.asterfield.dev`
   leads to `http://maply-bot:8080`, and `maply.ws04.cc` stays as it is. Nobody
   sees it yet: a temporary redirect rule in the zone `asterfield.dev` sends
   `framy.asterfield.dev` and `maply.asterfield.dev` to their old names with a
   302, until each has moved.
   *Check:* `curl -sI https://maply.asterfield.dev/about` says 302 to
   `maply.ws04.cc`.
2. **The account.** It runs at `https://account.asterfield.dev`, and its
   `clients.json` has maply's new address three times: `url`, `redirect_uris`
   and `events_url`.
   *Check:* `curl -s https://account.asterfield.dev/.well-known/openid-configuration`
   names that address as `issuer`, and `https://account.asterfield.dev/healthz`
   says 200: without it nobody is signed in, by the button or by itself.
   `curl 'https://account.asterfield.dev/oauth/authorize?client_id=maply'` says
   "This is not an address of the service." when the account has maply's
   secret, and "No service of ours is called this." when it does not: then the
   button leads to that line.
3. **The way back**, before the deploy. maply's own sign-in is registered for
   `maply.ws04.cc` alone, so at the new address it does not work, and if the
   account lets maply down there would be no way in at all. Add
   `https://maply.asterfield.dev/auth/telegram/callback` in BotFather's Web
   Login and `https://maply.asterfield.dev/auth/google/callback` in the Google
   client, both beside the old ones (sections 1 and 2 of
   [`sign-in.md`](sign-in.md)).
   *Check:* both lists name two addresses each. A wrong one is only seen once
   `ASTERFIELD_ISSUER` is away.
   *Back:* nothing uses them, they can stay.
4. **Out of the temporary rule**, before the deploy and never after it. In the
   zone `asterfield.dev`, Rules, Redirect Rules, take `maply.asterfield.dev` out
   of the 302 and leave framy in it. The new release sends a browser from the
   old name to the new one, and with this rule on it would be sent back, round
   and round. The release from before sends nobody, so until the deploy maply
   just answers by both names; only a sign-in begun by the new one ends with
   "expired".
   *Check:* `curl -sI https://maply.asterfield.dev/about` says 200, and the
   second `curl -sI https://maply.asterfield.dev/vendor/maplibre-gl-5.6.0/maplibre-gl.css`
   says `cf-cache-status: HIT`. maply needs no cache rule: Cloudflare keeps
   `.jpg`, `.png`, `.js` and `.css` by itself. A rule on `ws04.cc` that names
   maply has to be made again here, and so has the managed robots.txt, if it is
   wanted: maply has none of its own.
   *Back:* put it into the rule again, as long as step 5 is not done.
5. **The release.** Not between five and six in the morning: the nightly
   `ws04-backup` reads every table, a migration that changes one waits for it,
   and every request waits for the migration. In `/opt/stacks/maply/.env` set
   `APP_URL=https://maply.asterfield.dev/` and the `ASTERFIELD_…` lines
   ([`sign-in.md`](sign-in.md#6-the-asterfield-account)), then deploy. A line
   with the old address there wins over the new default in the compose file.
   *Check:* `curl -s https://maply.asterfield.dev/today | grep -o '<link rel="canonical"[^>]*>'`
   names the new address, and so does the Play button of a new `/start` in the
   DM. Sign in on the site.
   *Back:* when only the account is the trouble, take `ASTERFIELD_ISSUER` away
   and restart: maply stays where it is, with its own two buttons (step 3).
   When it is all of it, turn the rule of step 6 off first, then put `APP_URL`
   back and deploy. Leave maply out of the temporary rule of step 4: a browser
   that kept a 301 of step 6 would go round in a circle with it.
6. **The redirect**, right after the deploy: until it is on, a sign-in begun by
   the old name ends with "expired". In the zone `ws04.cc`, Rules, Redirect
   Rules, a custom filter expression:

   ```text
   http.host eq "maply.ws04.cc" and (
     http.request.uri.path in {"/days" "/top" "/me" "/privacy" "/about" "/auth/asterfield/start" "/auth/telegram/start" "/auth/google/start"}
     or starts_with(http.request.uri.path, "/days/")
     or starts_with(http.request.uri.path, "/party/")
     or starts_with(http.request.uri.path, "/u/")
     or starts_with(http.request.uri.path, "/p/")
   )
   ```

   Type Dynamic, expression
   `concat("https://maply.asterfield.dev", http.request.uri.path)`, "Preserve
   query string" on. Take 302 for the first day and 301 after it: a browser
   keeps a 301, and turning the rule off does not reach it.
   *Check:*

   ```sh
   # 301 or 302 to the same path and query at the new name
   curl -sI 'https://maply.ws04.cc/days/1?lang=uk' | grep -i '^location\|^HTTP'
   curl -sI 'https://maply.ws04.cc/auth/asterfield/start?return_to=/' | grep -i '^location\|^HTTP'
   # 200, no redirect
   for p in / /today /play /api/site/today /icon/maply-180.png; do
     curl -s -o /dev/null -w "%{http_code} $p\n" "https://maply.ws04.cc$p"
   done
   ```

   Then press Play under an old post in the DM: the game opens, and Back and
   sharing work. Open `https://maply.ws04.cc/` in a browser: it ends at the new
   address.
   *Back:* turn the rule off. Leave the new name in the tunnel, for browsers
   that kept a 301.
7. **BotFather**, for @maplyin_bot: the address of the Mini App `play`
   (`/editapp`), and the menu button (Bot Settings, Menu Button), which maply
   does not set itself. If the main Mini App or a privacy policy is set there,
   those too. The test bot has its own.
   *Check:* `t.me/maplyin_bot/play` and the menu button open the game, and in
   the Mini App the note under the username on the profile names the new
   address.
   *Back:* the old address in the same places. Both work at any time, as both
   names lead to maply.
8. **Mapillary**, whenever: the address in the application `maply` at
   <https://www.mapillary.com/dashboard/developers>. Only the curation scripts
   use its token, and no code sends the address.

### What needs no new address

- **Search Console and Google's brand verification** of maply's own Google
  client. With `ASTERFIELD_ISSUER` set no sign-in begins with it or with Web
  Login: `/auth/telegram/start` and `/auth/google/start` lead to the account,
  and so do the link and the ticket. Their keys stay in `.env`, for the way
  back (step 3).
- **`/setdomain` at BotFather.** It is for the old login widget and `login_url`
  buttons. maply has neither.
- **The result card.** Its browser asks `http://maply-bot:8080`.

### When the old name can go

Every DM post and menu sent before the move opens it, and so do links people
shared. Once it is gone, those buttons are dead. Keep it for months, not days,
and take the rule and the tunnel's hostname away together.

## Verification

```sh
gofmt -l .
go vet ./...
go test -race ./...
docker compose -f deploy/ws04/compose.yaml config
```

The database tests need a real PostgreSQL and a disposable database whose name
contains `test`; they refuse to run anywhere else:

```sh
MAPLY_TEST_DATABASE_URL=postgres://maply:maply@localhost:5432/maply_test?sslmode=disable \
  go test -tags=integration -p 1 ./...
```

CI additionally runs `go mod verify`, `govulncheck`, the Docker build, and
Compose validation.

For `beta`, `rc`, and stable: one full day on the test bot with the schedule
compressed, in a DM and in a group, including a restart in the middle of the
day. The morning post, the intrigue and the result arrive exactly once each, and
no API response or log line contains the place's coordinates before the reveal.
