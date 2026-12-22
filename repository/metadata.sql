-- The metadata of one platform of a repository: Design.md, under
-- Repositories. Both implementations make a metadata file with exactly these
-- statements, with application_id 1330790989 and user_version 1.

CREATE TABLE repository (
  publisher TEXT NOT NULL,
  name TEXT NOT NULL,
  os TEXT NOT NULL,
  arch TEXT NOT NULL
) STRICT;

CREATE TABLE package (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  version TEXT NOT NULL,
  header TEXT NOT NULL,
  signatures TEXT NOT NULL,
  size INTEGER NOT NULL,
  UNIQUE (name, version)
) STRICT;

CREATE TABLE channel (
  channel TEXT NOT NULL,
  package INTEGER NOT NULL REFERENCES package (id) ON DELETE CASCADE,
  PRIMARY KEY (channel, package)
) STRICT, WITHOUT ROWID;

CREATE TABLE yanked (
  name TEXT NOT NULL,
  version TEXT NOT NULL,
  PRIMARY KEY (name, version)
) STRICT, WITHOUT ROWID;
