-- What makes a tree's database of user_version 1 one of user_version 2: the
-- table that version added, as state.sql has it.
CREATE TABLE config (
  namespace TEXT NOT NULL,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  value TEXT NOT NULL,
  PRIMARY KEY (namespace, name)
) STRICT, WITHOUT ROWID;
