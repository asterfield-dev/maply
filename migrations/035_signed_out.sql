-- SPDX-License-Identifier: Apache-2.0
-- When somebody last signed out of maply on every device (docs/sign-in.md,
-- "Signing in by itself"). Another browser of theirs may still be signed in to
-- the Asterfield account, and would be back here by itself with the next page
-- it opens: not with a sign-in there from before this. It only adds: the
-- version before this one runs on this schema as it is.
ALTER TABLE account ADD COLUMN IF NOT EXISTS signed_out_at TIMESTAMPTZ;
