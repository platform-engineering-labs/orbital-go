-- A tree's database: Design.md, under Trees. Both implementations make it
-- with exactly these statements, with application_id 1330795348 and
-- user_version 2. One of user_version 1 has every table but `config`, and is
-- made this by state-1-to-2.sql when it is next opened to be changed.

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

-- The transactions: what was asked for, and how each stands. At most one is
-- open.
CREATE TABLE tx (
  id TEXT PRIMARY KEY,
  policy TEXT NOT NULL,
  reverses TEXT,
  status TEXT NOT NULL
) STRICT, WITHOUT ROWID;

CREATE UNIQUE INDEX tx_open ON tx (status) WHERE status = 'open';

-- The jobs of a transaction, as they were asked, in order.
CREATE TABLE tx_job (
  tx TEXT NOT NULL REFERENCES tx (id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  kind TEXT NOT NULL,
  target TEXT,
  dependents INTEGER NOT NULL,
  PRIMARY KEY (tx, seq)
) STRICT, WITHOUT ROWID;

-- What a transaction does to fulfil its jobs, in order.
CREATE TABLE tx_operation (
  tx TEXT NOT NULL REFERENCES tx (id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  change TEXT NOT NULL,
  package TEXT NOT NULL,
  requested INTEGER NOT NULL,
  frozen INTEGER NOT NULL,
  done INTEGER NOT NULL,
  PRIMARY KEY (tx, seq)
) STRICT, WITHOUT ROWID;

-- The trust list: the repositories a tree takes packages from. A
-- repository is in it once.
CREATE TABLE repository (
  publisher TEXT NOT NULL,
  name TEXT NOT NULL,
  address TEXT NOT NULL,
  shorthand INTEGER NOT NULL,
  publish TEXT,
  priority INTEGER NOT NULL,
  prune INTEGER NOT NULL,
  enabled INTEGER NOT NULL,
  fetch_credential TEXT,
  publish_credential TEXT,
  PRIMARY KEY (publisher, name)
) STRICT, WITHOUT ROWID;

CREATE TABLE repository_channel (
  publisher TEXT NOT NULL,
  name TEXT NOT NULL,
  channel TEXT NOT NULL,
  PRIMARY KEY (publisher, name, channel),
  FOREIGN KEY (publisher, name) REFERENCES repository (publisher, name) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;

-- A publisher's trust snapshot, as opki writes it.
CREATE TABLE trust (
  publisher TEXT PRIMARY KEY,
  snapshot TEXT NOT NULL
) STRICT, WITHOUT ROWID;

-- What the tree was told that is not a package or a repository, by what it
-- is for: `properties` is the values its Treefile was applied with. A value
-- is text, with what it is written as beside it.
CREATE TABLE config (
  namespace TEXT NOT NULL,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  value TEXT NOT NULL,
  PRIMARY KEY (namespace, name)
) STRICT, WITHOUT ROWID;

-- The tree's intent: what the Treefiles that were applied to it said, as one.
-- It is what they evaluated to, and not what they were written as. `kind` is
-- `setting`, for `os`, `arch`, `security` and `history` where they were said;
-- `repository`, by its publisher and name, whose value is the repository as
-- JSON; `package`, by its publisher and name, whose value is what is asked
-- of it; and `property`, the value a property of the Treefiles came to, with
-- what it is written as in `type`. `seq` is the order within a kind.
CREATE TABLE intent (
  kind TEXT NOT NULL,
  seq INTEGER NOT NULL,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  value TEXT NOT NULL,
  PRIMARY KEY (kind, name)
) STRICT, WITHOUT ROWID;

-- The Treefiles the intent is from, in the order they were applied: the
-- first since the intent was last made anew, and each that was laid over
-- it. `source` is the Treefile as it was written, so that it can be
-- evaluated again with other values for its properties, and `replayable`
-- whether it can be: one that imports files beside it cannot. A tree with
-- no row here has no intent.
CREATE TABLE intent_layer (
  seq INTEGER PRIMARY KEY,
  mode TEXT NOT NULL,
  origin TEXT NOT NULL,
  applied TEXT NOT NULL,
  source TEXT NOT NULL,
  replayable INTEGER NOT NULL
) STRICT;

-- What was written when the tree was configured: each file a template of a
-- package wrote, by where it is in the tree, with the name of the template
-- and the digest of what was written. A file that is written is its
-- package's, and is in no archive: so this is what says what it is to be.
-- A package with a template and no row here for it has not been configured.
CREATE TABLE rendered (
  path TEXT PRIMARY KEY,
  package INTEGER NOT NULL REFERENCES package (id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  digest TEXT NOT NULL
) STRICT, WITHOUT ROWID;

-- The files a Treefile of the intent named and did not import: the text of a
-- template it gave by where its file is. They are kept with the Treefile,
-- each by where it was beside it, so that the Treefile is evaluated again
-- with nothing but the tree at hand.
CREATE TABLE intent_layer_file (
  layer INTEGER NOT NULL REFERENCES intent_layer (seq) ON DELETE CASCADE,
  path TEXT NOT NULL,
  text TEXT NOT NULL,
  PRIMARY KEY (layer, path)
) STRICT, WITHOUT ROWID;
