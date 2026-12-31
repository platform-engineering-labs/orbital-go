-- What makes a tree's database of user_version 3 one of user_version 4: the
-- table that version added, as state.sql has it.
CREATE TABLE rendered (
  path TEXT PRIMARY KEY,
  package INTEGER NOT NULL REFERENCES package (id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  digest TEXT NOT NULL
) STRICT, WITHOUT ROWID;
