-- The user's signing keys: Design.md, under Trees. Both implementations make
-- it with exactly these statements, with application_id 1330795339 and
-- user_version 1.

CREATE TABLE key (
  publisher TEXT PRIMARY KEY NOT NULL,
  certificate TEXT NOT NULL,
  key TEXT NOT NULL
) STRICT, WITHOUT ROWID;
