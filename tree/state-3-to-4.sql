-- What makes a tree's database of user_version 3 one of user_version 4: the
-- tables that version added, as state.sql has them.
CREATE TABLE rendered (
  path TEXT PRIMARY KEY,
  package INTEGER NOT NULL REFERENCES package (id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  digest TEXT NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE intent_layer_file (
  layer INTEGER NOT NULL REFERENCES intent_layer (seq) ON DELETE CASCADE,
  path TEXT NOT NULL,
  text TEXT NOT NULL,
  PRIMARY KEY (layer, path)
) STRICT, WITHOUT ROWID;
