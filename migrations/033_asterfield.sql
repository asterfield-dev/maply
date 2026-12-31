-- SPDX-License-Identifier: Apache-2.0
-- Sign-in through the Asterfield account (docs/sign-in.md). It only adds: the
-- version before this one runs on this schema as it is, and with the setting
-- taken away the site signs people in by itself again.
--
-- sub is the number the Asterfield account gives a person for maply alone. An
-- account may have several: someone who made two Asterfield accounts, one with
-- Telegram and one with Google, comes to the same maply account from both.
-- telegram_ids and google_subs are what Asterfield last said the person has
-- there, the main Telegram first. What was there and is not any more was
-- removed there, and the account loses it here too; a sign-in the account has
-- and Asterfield never named is the account's own and stays.
CREATE TABLE IF NOT EXISTS asterfield_link (
  sub          TEXT PRIMARY KEY CHECK (char_length(sub) BETWEEN 1 AND 255),
  account_id   UUID NOT NULL REFERENCES account(id) ON DELETE CASCADE,
  telegram_ids BIGINT[] NOT NULL DEFAULT '{}',
  google_subs  TEXT[] NOT NULL DEFAULT '{}',
  linked_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  told_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS asterfield_link_account_idx ON asterfield_link (account_id);
CREATE INDEX IF NOT EXISTS asterfield_link_google_idx ON asterfield_link USING gin (google_subs);

-- A session that came of an Asterfield sign-in, and of whose: "Sign out
-- everywhere" there ends these. The sessions from before have none and go on.
ALTER TABLE session ADD COLUMN IF NOT EXISTS asterfield_sub TEXT;
CREATE INDEX IF NOT EXISTS session_asterfield_idx ON session (asterfield_sub) WHERE asterfield_sub IS NOT NULL;
ALTER TABLE session DROP CONSTRAINT IF EXISTS session_via_check;
ALTER TABLE session ADD CONSTRAINT session_via_check CHECK (via IN ('telegram', 'google', 'asterfield'));

-- The events of Asterfield already done, by their jti. One that comes again,
-- because its answer was lost, must not end a session started since.
CREATE TABLE IF NOT EXISTS asterfield_event (
  jti         TEXT PRIMARY KEY CHECK (char_length(jti) BETWEEN 1 AND 255),
  received_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS asterfield_event_received_idx ON asterfield_event (received_at);
