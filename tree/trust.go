package tree

import (
	"cmp"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// A tree's trust list, and the trust snapshots of its publishers. Both are in
// the tree's database.
//
// The trust list is the repositories a tree takes packages from. An entry
// names a credential and does not hold one, so the list is no secret.

// TrustEntry is a repository in a tree's trust list.
type TrustEntry struct {
	// Address is where the repository is, which says whose it is and its
	// name. Of one that was added by its short name, it is where the
	// repository was last found.
	Address repository.Address
	// Shorthand is whether it was added by its short name,
	// publisher/reponame: where it is is then looked up again each time the
	// tree reaches it, and Address is only the last place it was found.
	Shorthand bool
	// Publish is where to publish to, if that is somewhere else, or nil.
	Publish *repository.Address
	// Channels are the channels the tree takes packages from, at least one.
	// What the list gives back is in order, each once.
	Channels []repository.Channel
	// Priority is which repository comes first: a lower number does.
	Priority uint32
	// Prune is how many versions of a package a publish keeps. 0 keeps them
	// all.
	Prune uint32
	// Enabled is whether the tree uses it.
	Enabled bool
	// FetchCredential is the name of the credential to fetch with, if
	// HasFetchCredential. Without one, what the machine has is used.
	FetchCredential    string
	HasFetchCredential bool
	// PublishCredential is the name of the credential to publish with, if
	// HasPublishCredential.
	PublishCredential    string
	HasPublishCredential bool
}

// NewTrustEntry returns an entry for the repository at address, with the
// channels given: used, with priority 0, keeping every version, and with
// what the machine has for credentials.
func NewTrustEntry(address repository.Address, channels ...repository.Channel) TrustEntry {
	return TrustEntry{Address: address, Channels: channels, Enabled: true}
}

// NamedTrustEntry returns an entry for the repository that was added by its
// short name and found at address: as [NewTrustEntry], and found again each
// time the tree reaches it.
func NamedTrustEntry(address repository.Address, channels ...repository.Channel) TrustEntry {
	entry := NewTrustEntry(address, channels...)
	entry.Shorthand = true
	return entry
}

// Repository returns which repository it is the entry of.
func (e TrustEntry) Repository() repository.RepositoryName { return e.Address.Repository() }

// Validate fails with [orbital.CodeInvalidChannel] if the entry has no
// channel, and with [orbital.CodeInvalidRepository] if where it publishes to
// is another repository, or a credential's name is empty.
func (e TrustEntry) Validate() error {
	if len(e.Channels) == 0 {
		return errorf(orbital.CodeInvalidChannel, "invalid channel: %s has no channels: at least one is required", e.Repository())
	}
	if e.Publish != nil && (e.Publish.Publisher != e.Address.Publisher || e.Publish.Name != e.Address.Name) {
		return errorf(orbital.CodeInvalidRepository, "invalid repository: %s: its publish address is for a different repository", e.Repository())
	}
	if (e.HasFetchCredential && e.FetchCredential == "") || (e.HasPublishCredential && e.PublishCredential == "") {
		return errorf(orbital.CodeInvalidRepository, "invalid repository: %s: a credential name must not be empty", e.Repository())
	}
	return nil
}

func repositoryExists(tx *sql.Tx, publisher opki.Domain, name orbital.Name) (bool, error) {
	var one int
	err := tx.QueryRow("SELECT 1 FROM repository WHERE publisher = ?1 AND name = ?2",
		publisher.String(), name.String()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, wrapState(err)
}

func writeEntry(tx *sql.Tx, entry TrustEntry) error {
	publisher, name := entry.Address.Publisher.String(), entry.Address.Name.String()
	if _, err := tx.Exec("DELETE FROM repository WHERE publisher = ?1 AND name = ?2", publisher, name); err != nil {
		return stateError(err)
	}
	optional := func(text string, has bool) any {
		if has {
			return text
		}
		return nil
	}
	var publish any
	if entry.Publish != nil {
		publish = entry.Publish.URI
	}
	if _, err := tx.Exec(
		"INSERT INTO repository (publisher, name, address, shorthand, publish, priority, prune, enabled, "+
			"fetch_credential, publish_credential) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10)",
		publisher, name, entry.Address.URI, entry.Shorthand, publish, entry.Priority, entry.Prune, entry.Enabled,
		optional(entry.FetchCredential, entry.HasFetchCredential),
		optional(entry.PublishCredential, entry.HasPublishCredential),
	); err != nil {
		return stateError(err)
	}
	for _, channel := range entry.Channels {
		if _, err := tx.Exec(
			"INSERT OR IGNORE INTO repository_channel (publisher, name, channel) VALUES (?1, ?2, ?3)",
			publisher, name, channel.String()); err != nil {
			return stateError(err)
		}
	}
	return nil
}

func (s *State) putRepository(entry TrustEntry, there bool) error {
	if err := entry.Validate(); err != nil {
		return err
	}
	if err := s.settled(); err != nil {
		return err
	}
	return s.within(func(tx *sql.Tx) error {
		exists, err := repositoryExists(tx, entry.Address.Publisher, entry.Address.Name)
		switch {
		case err != nil:
			return err
		case exists && !there:
			return errorf(orbital.CodeRepositoryExists, "repository %s is already in the tree", entry.Repository())
		case !exists && there:
			return errorf(orbital.CodeNoSuchRepository, "repository %s not found", entry.Repository())
		}
		return writeEntry(tx, entry)
	})
}

// AddRepository adds a repository to the trust list.
//
// It fails as [TrustEntry.Validate] does, with
// [orbital.CodeRepositoryExists] if the repository is in the list, since to
// take another channel of it its entry is changed, and with
// [orbital.CodeUnfinishedTransaction] while a transaction is open.
func (s *State) AddRepository(entry TrustEntry) error { return s.putRepository(entry, false) }

// UpdateRepository puts entry in the place of the entry the trust list has
// for its repository. It fails as [State.AddRepository] does, but with
// [orbital.CodeNoSuchRepository] if the repository is not in the list.
func (s *State) UpdateRepository(entry TrustEntry) error { return s.putRepository(entry, true) }

// moveRepository keeps where a repository that was added by its short name
// is now, in the place of where it was last found. Nothing else of its entry
// changes. It is not a change that anybody asked for, so it is made while a
// transaction is open too, as a refresh is. It fails with
// [orbital.CodeInvalidRepository] if the address is of another repository.
func (s *State) moveRepository(named repository.RepositoryName, address repository.Address) error {
	if address.Repository() != named {
		return errorf(orbital.CodeInvalidRepository, "invalid repository: %s is not the address of %s", address, named)
	}
	_, err := s.db.Exec("UPDATE repository SET address = ?3 WHERE publisher = ?1 AND name = ?2 AND shorthand",
		named.Publisher.String(), named.Name.String(), address.URI)
	return wrapState(err)
}

// RemoveRepository takes a repository out of the trust list, and returns its
// entry. The publisher's trust snapshot goes with the publisher's last
// repository. It fails with [orbital.CodeNoSuchRepository], and with
// [orbital.CodeUnfinishedTransaction] while a transaction is open.
func (s *State) RemoveRepository(named repository.RepositoryName) (*TrustEntry, error) {
	if err := s.settled(); err != nil {
		return nil, err
	}
	entry, err := s.Repository(named)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return nil, errorf(orbital.CodeNoSuchRepository, "repository %s not found", named)
	}
	publisher, name := named.Publisher, named.Name
	return entry, s.within(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM repository WHERE publisher = ?1 AND name = ?2",
			publisher.String(), name.String()); err != nil {
			return stateError(err)
		}
		_, err := tx.Exec("DELETE FROM trust WHERE publisher = ?1 "+
			"AND NOT EXISTS (SELECT 1 FROM repository WHERE publisher = ?1)", publisher.String())
		return wrapState(err)
	})
}

// Repository returns the entry of a repository, or nil if it is not in the
// trust list. It is read by its publisher and name, which the list is kept
// by.
func (s *State) Repository(name repository.RepositoryName) (*TrustEntry, error) {
	entries, err := s.entries(&name)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	return &entries[0], nil
}

// Repositories returns the trust list, in the order the repositories come:
// by priority, a lower number first, and then by publisher and name.
func (s *State) Repositories() ([]TrustEntry, error) { return s.entries(nil) }

// entries reads the trust list, or with only the entry of one repository.
func (s *State) entries(only *repository.RepositoryName) ([]TrustEntry, error) {
	all, onlyPublisher, onlyName := only == nil, "", ""
	if only != nil {
		onlyPublisher, onlyName = only.Publisher.String(), only.Name.String()
	}
	channels := map[[2]string][]repository.Channel{}
	rows, err := s.db.Query("SELECT publisher, name, channel FROM repository_channel "+
		"WHERE ?1 OR (publisher = ?2 AND name = ?3) ORDER BY channel", all, onlyPublisher, onlyName)
	if err != nil {
		return nil, stateError(err)
	}
	for rows.Next() {
		var publisher, name, text string
		if err := rows.Scan(&publisher, &name, &text); err != nil {
			rows.Close()
			return nil, stateError(err)
		}
		channel, err := repository.ParseChannel(text)
		if err != nil {
			rows.Close()
			return nil, invalidState("repository %s/%s: %v", publisher, name, err)
		}
		key := [2]string{publisher, name}
		channels[key] = append(channels[key], channel)
	}
	if err := rows.Close(); err != nil {
		return nil, stateError(err)
	}

	rows, err = s.db.Query("SELECT publisher, name, address, shorthand, publish, priority, prune, enabled, "+
		"fetch_credential, publish_credential FROM repository WHERE ?1 OR (publisher = ?2 AND name = ?3)",
		all, onlyPublisher, onlyName)
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	entries := []TrustEntry{}
	for rows.Next() {
		var publisher, name, address string
		var publish, fetchWith, publishWith sql.NullString
		var entry TrustEntry
		if err := rows.Scan(&publisher, &name, &address, &entry.Shorthand, &publish, &entry.Priority,
			&entry.Prune, &entry.Enabled, &fetchWith, &publishWith); err != nil {
			return nil, stateError(err)
		}
		bad := func(err error) error { return invalidState("repository %s/%s: %v", publisher, name, err) }
		if entry.Address, err = repository.ParseAddress(address); err != nil {
			return nil, bad(err)
		}
		if entry.Address.Publisher.String() != publisher || entry.Address.Name.String() != name {
			return nil, bad(errors.New("its address belongs to a different repository"))
		}
		if publish.Valid {
			parsed, err := repository.ParseAddress(publish.String)
			if err != nil {
				return nil, bad(err)
			}
			entry.Publish = &parsed
		}
		entry.Channels = channels[[2]string{publisher, name}]
		entry.FetchCredential, entry.HasFetchCredential = fetchWith.String, fetchWith.Valid
		entry.PublishCredential, entry.HasPublishCredential = publishWith.String, publishWith.Valid
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	slices.SortFunc(entries, func(a, b TrustEntry) int {
		return cmp.Or(
			cmp.Compare(a.Priority, b.Priority),
			cmp.Compare(a.Address.Publisher.String(), b.Address.Publisher.String()),
			cmp.Compare(a.Address.Name.String(), b.Address.Name.String()),
		)
	})
	return entries, nil
}

// SetTrust keeps a publisher's trust snapshot, in the place of the one the
// tree has for it.
func (s *State) SetTrust(trust *opki.DomainTrust) error {
	_, err := s.db.Exec("INSERT INTO trust (publisher, snapshot) VALUES (?1, ?2) "+
		"ON CONFLICT (publisher) DO UPDATE SET snapshot = excluded.snapshot",
		trust.Domain.String(), string(trust.JSON()))
	return wrapState(err)
}

// Trust returns the trust snapshot the tree has for a publisher, or nil.
func (s *State) Trust(publisher opki.Domain) (*opki.DomainTrust, error) {
	var text string
	err := s.db.QueryRow("SELECT snapshot FROM trust WHERE publisher = ?1", publisher.String()).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, stateError(err)
	}
	trust, err := opki.ParseDomainTrust([]byte(text))
	if err != nil {
		return nil, invalidState("trust data for %s: %v", publisher, err)
	}
	if trust.Domain != publisher {
		return nil, invalidState("trust data for %s belongs to a different publisher", publisher)
	}
	return trust, nil
}

// RepositoryChange is what [State.SetRepositories] did to one repository.
type RepositoryChange struct {
	// Repository is which repository.
	Repository repository.RepositoryName
	// Done is what was done to it.
	Done TrustChange
}

// TrustChange is what making the trust list be what was said did to a
// repository.
type TrustChange string

const (
	// TrustAdded is that it was not in the list, and is.
	TrustAdded TrustChange = "added"
	// TrustChanged is that it was in the list, and its entry is another.
	TrustChanged TrustChange = "changed"
	// TrustRemoved is that it was in the list, and is not.
	TrustRemoved TrustChange = "removed"
)

// SetRepositories makes the trust list be entries, whole or not at all: what
// is missing is added, what differs is changed, and what is not among them
// is taken out, with the trust snapshot of a publisher whose last repository
// goes. It says what was done to each repository that was touched, in the
// order of their names.
//
// Every entry is looked at before anything is changed, and the change is one
// transaction of the database: where it is refused, the list and the
// snapshots are as they were.
//
// It fails as [TrustEntry.Validate] does, for any entry; with
// [orbital.CodeInvalidRepository] if a repository is among them twice; and
// with [orbital.CodeUnfinishedTransaction] while a transaction is open.
func (s *State) SetRepositories(entries []TrustEntry) ([]RepositoryChange, error) {
	wanted := map[repository.RepositoryName]TrustEntry{}
	for _, entry := range entries {
		if err := entry.Validate(); err != nil {
			return nil, err
		}
		if _, twice := wanted[entry.Repository()]; twice {
			return nil, errorf(orbital.CodeInvalidRepository, "%s is listed more than once", entry.Repository())
		}
		wanted[entry.Repository()] = entry
	}
	if err := s.settled(); err != nil {
		return nil, err
	}
	held, err := s.Repositories()
	if err != nil {
		return nil, err
	}
	var done []RepositoryChange
	err = s.within(func(tx *sql.Tx) error {
		was := map[repository.RepositoryName]TrustEntry{}
		for _, entry := range held {
			was[entry.Repository()] = entry
			if _, stays := wanted[entry.Repository()]; stays {
				continue
			}
			if _, err := tx.Exec("DELETE FROM repository WHERE publisher = ?1 AND name = ?2",
				entry.Address.Publisher.String(), entry.Address.Name.String()); err != nil {
				return stateError(err)
			}
			done = append(done, RepositoryChange{entry.Repository(), TrustRemoved})
		}
		for name, entry := range wanted {
			before, there := was[name]
			switch {
			case there && reflect.DeepEqual(before, entry):
				continue
			case there:
				done = append(done, RepositoryChange{name, TrustChanged})
			default:
				done = append(done, RepositoryChange{name, TrustAdded})
			}
			if err := writeEntry(tx, entry); err != nil {
				return err
			}
		}
		_, err := tx.Exec("DELETE FROM trust WHERE NOT EXISTS " +
			"(SELECT 1 FROM repository WHERE repository.publisher = trust.publisher)")
		return wrapState(err)
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(done, func(a, b RepositoryChange) int {
		return strings.Compare(a.Repository.String()+string(a.Done), b.Repository.String()+string(b.Done))
	})
	return done, nil
}
