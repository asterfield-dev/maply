-- SPDX-License-Identifier: Apache-2.0
-- A browser that somebody put out of maply from another one may still be
-- signed in to the Asterfield account, and would be back here by itself with
-- the next page it opens (docs/sign-in.md, "Signing in by itself"). These two
-- keep it out until somebody presses the button there. They only add: the
-- version before this one runs on this schema as it is.

-- The browsers whose session ended with "Sign out on every device" or with the
-- account deleted. Nothing of who it was: the hash of a cookie that opens
-- nothing any more, for as long as the browser keeps it.
CREATE TABLE IF NOT EXISTS session_put_out (
  token_hash BYTEA PRIMARY KEY CHECK (length(token_hash) = 32),
  until      TIMESTAMPTZ NOT NULL
);

-- When somebody last signed out on every device, for a browser that had no
-- session here then: not with a sign-in to Asterfield from before this.
ALTER TABLE account ADD COLUMN IF NOT EXISTS signed_out_at TIMESTAMPTZ;
