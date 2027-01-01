-- SPDX-License-Identifier: Apache-2.0
-- Who is out when somebody signs out of the Asterfield account, and what a
-- sign-in removed there still opens (docs/sign-in.md): nothing. It only adds
-- and allows more: the version before this one runs on this schema as it is.

-- An account may be without a Telegram and without a Google: both were
-- removed in Asterfield, or are another person's there now. Who it belongs to
-- is in asterfield_link, and it gets what they have at their next sign-in.
-- Nobody else comes to it.
ALTER TABLE account DROP CONSTRAINT IF EXISTS account_check;

-- Who has in Asterfield now what this person was last said to have there.
-- Should the next news of them be that they are gone, it was one person all
-- along, who came back before maply heard that they had left.
ALTER TABLE asterfield_link ADD COLUMN IF NOT EXISTS taken_by TEXT;

-- Asterfield's own count of the changes of a person: of two things it said of
-- them it tells which is the newer, whichever maply heard last.
ALTER TABLE asterfield_link ADD COLUMN IF NOT EXISTS version BIGINT NOT NULL DEFAULT 0;

-- The session of the browser at Asterfield that let this one in, its `sid`: a
-- sign-out of that browser ends these. created_at of such a session is the
-- time of its sign-in by Asterfield's clock, the `iat` of the ID token, which
-- its sign-outs are compared with.
ALTER TABLE session ADD COLUMN IF NOT EXISTS asterfield_sid TEXT;

-- The last sign-out of a person, and of each browser of theirs, by the clock
-- of Asterfield: one without a sid is of everything. A sign-in from before it
-- opens no session, when the sign-out overtook it on its way. An ID token
-- lives ten minutes, and these rows an hour.
CREATE TABLE IF NOT EXISTS asterfield_out (
  sub         TEXT NOT NULL CHECK (char_length(sub) BETWEEN 1 AND 255),
  sid         TEXT NOT NULL DEFAULT '' CHECK (char_length(sid) <= 255),
  out_at      TIMESTAMPTZ NOT NULL,
  received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (sub, sid)
);
CREATE INDEX IF NOT EXISTS asterfield_out_received_idx ON asterfield_out (received_at);
