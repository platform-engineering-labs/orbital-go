-- The registry of a user's trees: Design.md, under Trees. Both
-- implementations make it with exactly these statements, with
-- application_id 1330795602 and user_version 1.

CREATE TABLE tree (
  name TEXT PRIMARY KEY NOT NULL,
  path TEXT NOT NULL UNIQUE
) STRICT, WITHOUT ROWID;
