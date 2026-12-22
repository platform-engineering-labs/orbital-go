-- A tree's database: Design.md, under Trees. Both implementations make it
-- with exactly these statements, with application_id 1330795348 and
-- user_version 1.

-- What is installed: a row for each package.
CREATE TABLE package (
  id INTEGER PRIMARY KEY,
  publisher TEXT NOT NULL,
  name TEXT NOT NULL,
  version TEXT NOT NULL,
  header TEXT NOT NULL,
  manifest TEXT NOT NULL,
  requested INTEGER NOT NULL,
  frozen INTEGER NOT NULL,
  installed_by TEXT NOT NULL,
  UNIQUE (publisher, name)
) STRICT;

-- What each package has in the tree: a row for each path of each package.
CREATE TABLE object (
  path TEXT NOT NULL,
  package INTEGER NOT NULL REFERENCES package (id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  PRIMARY KEY (path, package)
) STRICT, WITHOUT ROWID;

CREATE INDEX object_of_package ON object (package);
