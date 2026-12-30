-- What makes a tree's database of user_version 2 one of user_version 3: the
-- tables that version added, as state.sql has them.
CREATE TABLE intent (
  kind TEXT NOT NULL,
  seq INTEGER NOT NULL,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  value TEXT NOT NULL,
  PRIMARY KEY (kind, name)
) STRICT, WITHOUT ROWID;

CREATE TABLE intent_layer (
  seq INTEGER PRIMARY KEY,
  mode TEXT NOT NULL,
  origin TEXT NOT NULL,
  applied TEXT NOT NULL,
  source TEXT NOT NULL,
  replayable INTEGER NOT NULL
) STRICT;
