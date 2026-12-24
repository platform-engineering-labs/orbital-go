package tree

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
)

// A tree's database has its transactions too: what was asked for, and each
// operation that fulfils it. They are there so that one can be pointed at by
// its id and reversed, and one that did not finish taken up again.

// Status is how a transaction stands.
type Status string

const (
	// StatusOpen: it has operations that are not done, or was not closed.
	StatusOpen Status = "open"
	// StatusDone: every operation was done.
	StatusDone Status = "done"
	// StatusAbandoned: it was closed as it stood.
	StatusAbandoned Status = "abandoned"
)

// Change is what an operation does to a package.
type Change string

const (
	ChangeInstall Change = "install"
	ChangeRemove  Change = "remove"
)

// Operation is one thing a transaction does, to one package.
type Operation struct {
	Change  Change
	Package orbital.ID
	// Requested is, for a package that is installed, whether it is recorded
	// as asked for, and for one that is removed, whether it was.
	Requested bool
	// Frozen is, for a package that is installed, whether it is frozen once
	// it is, and for one that is removed, whether it was.
	Frozen bool
	Done   bool
}

// InstallOf is the operation that installs a package, recorded as asked for
// or not.
func InstallOf(id orbital.ID, requested bool) Operation {
	return Operation{Change: ChangeInstall, Package: id, Requested: requested}
}

// RemoveOf is the operation that removes a package. What it was, asked for
// and frozen, is filled in from what is installed when the transaction
// begins.
func RemoveOf(id orbital.ID) Operation {
	return Operation{Change: ChangeRemove, Package: id}
}

// Transaction is what was asked for, and what is done to fulfil it. When it
// began is in its id.
type Transaction struct {
	ID     TransactionID
	Jobs   []solve.Job
	Policy solve.Policy
	// Reverses is the transaction this one reverses, or nil.
	Reverses   *TransactionID
	Status     Status
	Operations []Operation
}

// Listed transactions: an id and how the transaction stands.
type TransactionStatus struct {
	ID     TransactionID
	Status Status
}

func invalidTransaction(id TransactionID, format string, args ...any) error {
	return errorf(orbital.CodeInvalidTransaction, "transaction %s: %s", id, fmt.Sprintf(format, args...))
}

func noSuchTransaction(id TransactionID) error {
	return errorf(orbital.CodeNoSuchTransaction, "transaction %s not found", id)
}

func statusOf(text string) (Status, error) {
	switch Status(text) {
	case StatusOpen, StatusDone, StatusAbandoned:
		return Status(text), nil
	}
	return "", invalidState("unknown transaction status %q", text)
}

// Unfinished returns the transaction that is open, or nil.
func (s *State) Unfinished() (*TransactionID, error) {
	var text string
	err := s.db.QueryRow("SELECT id FROM tx WHERE status = 'open'").Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, stateError(err)
	}
	id, err := ParseTransactionID(text)
	if err != nil {
		return nil, invalidState("%v", err)
	}
	return &id, nil
}

// settled is that no transaction is open.
func (s *State) settled() error {
	open, err := s.Unfinished()
	if err != nil || open == nil {
		return err
	}
	return errorf(orbital.CodeUnfinishedTransaction,
		"transaction %[1]s is unfinished: resume it with `transaction retry %[1]s` or close it with `transaction abandon %[1]s`", *open)
}

// Begin begins a transaction: it records what was asked for and every
// operation that will fulfil it, in order, none of them done. An operation
// that removes is given what the package is now, asked for and frozen.
//
// It fails with [orbital.CodeUnfinishedTransaction] while another is open,
// with [orbital.CodeNoSuchTransaction] if the one it reverses is not there,
// with [orbital.CodeNotInstalled] for an operation that removes a package
// which is not installed in that version, and with
// [orbital.CodeInvalidTransaction] if the id is used already.
func (s *State) Begin(id TransactionID, jobs []solve.Job, policy solve.Policy, reverses *TransactionID, operations []Operation) error {
	if err := s.settled(); err != nil {
		return err
	}
	return s.within(func(tx *sql.Tx) error {
		exists := func(id TransactionID) (bool, error) {
			var one int
			err := tx.QueryRow("SELECT 1 FROM tx WHERE id = ?1", id.String()).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return err == nil, wrapState(err)
		}
		if used, err := exists(id); err != nil {
			return err
		} else if used {
			return invalidTransaction(id, "a transaction with this id already exists")
		}
		// What is installed in place of another version says that it takes
		// that one out, so that the record has what there was before.
		for _, operation := range operations {
			if operation.Change != ChangeInstall {
				continue
			}
			name := operation.Package.Name
			var held string
			err := tx.QueryRow("SELECT version FROM package WHERE publisher = ?1 AND name = ?2",
				name.Publisher.String(), name.Name.String()).Scan(&held)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return wrapState(err)
			}
			removed := slices.ContainsFunc(operations, func(other Operation) bool {
				return other.Change == ChangeRemove && other.Package.Name == name && other.Package.Version.String() == held
			})
			if !removed {
				return invalidTransaction(id, "it installs %s without removing %s@%s, which is installed",
					operation.Package, name, held)
			}
		}
		var reversed any
		if reverses != nil {
			if there, err := exists(*reverses); err != nil {
				return err
			} else if !there {
				return noSuchTransaction(*reverses)
			}
			reversed = reverses.String()
		}
		policyText := "updated"
		if policy == solve.KeepInstalled {
			policyText = "installed"
		}
		if _, err := tx.Exec("INSERT INTO tx (id, policy, reverses, status) VALUES (?1, ?2, ?3, 'open')",
			id.String(), policyText, reversed); err != nil {
			return stateError(err)
		}
		for seq, job := range jobs {
			var kind string
			var target any
			switch job.Kind {
			case solve.JobInstall:
				text, err := job.Requirement.JSON()
				if err != nil {
					return err
				}
				kind, target = "install", string(text)
			case solve.JobRemove:
				kind, target = "remove", job.Name.String()
			case solve.JobUpdate:
				kind, target = "update", job.Name.String()
			case solve.JobUpgrade:
				kind = "upgrade"
			}
			if _, err := tx.Exec("INSERT INTO tx_job (tx, seq, kind, target, dependents) VALUES (?1, ?2, ?3, ?4, ?5)",
				id.String(), seq, kind, target, job.Kind == solve.JobRemove && bool(job.Dependents)); err != nil {
				return stateError(err)
			}
		}
		for seq, operation := range operations {
			requested, frozen := operation.Requested, operation.Frozen
			if operation.Change == ChangeRemove {
				name := operation.Package.Name
				err := tx.QueryRow(
					"SELECT requested, frozen FROM package WHERE publisher = ?1 AND name = ?2 AND version = ?3",
					name.Publisher.String(), name.Name.String(), operation.Package.Version.String(),
				).Scan(&requested, &frozen)
				if errors.Is(err, sql.ErrNoRows) {
					return errorf(orbital.CodeNotInstalled, "%s is not installed", operation.Package)
				}
				if err != nil {
					return stateError(err)
				}
			}
			if _, err := tx.Exec(
				"INSERT INTO tx_operation (tx, seq, change, package, requested, frozen, done) VALUES (?1, ?2, ?3, ?4, ?5, ?6, 0)",
				id.String(), seq, string(operation.Change), operation.Package.String(), requested, frozen); err != nil {
				return stateError(err)
			}
		}
		return nil
	})
}

func wrapState(err error) error {
	if err == nil {
		return nil
	}
	return stateError(err)
}

// Transactions returns the ids of the transactions and how each stands,
// oldest first.
func (s *State) Transactions() ([]TransactionStatus, error) {
	rows, err := s.db.Query("SELECT id, status FROM tx")
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	var all []TransactionStatus
	for rows.Next() {
		var text, status string
		if err := rows.Scan(&text, &status); err != nil {
			return nil, stateError(err)
		}
		id, err := ParseTransactionID(text)
		if err != nil {
			return nil, invalidState("%v", err)
		}
		stands, err := statusOf(status)
		if err != nil {
			return nil, err
		}
		all = append(all, TransactionStatus{id, stands})
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	slices.SortFunc(all, func(a, b TransactionStatus) int {
		return slices.Compare(a.ID[:], b.ID[:])
	})
	return all, nil
}

// Transaction returns a transaction, or nil if there is none of the id.
func (s *State) Transaction(id TransactionID) (*Transaction, error) {
	bad := func(format string, args ...any) error {
		return invalidState("transaction %s: %s", id, fmt.Sprintf(format, args...))
	}
	var policy, status string
	var reverses sql.NullString
	err := s.db.QueryRow("SELECT policy, reverses, status FROM tx WHERE id = ?1", id.String()).
		Scan(&policy, &reverses, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, stateError(err)
	}
	transaction := &Transaction{ID: id, Jobs: []solve.Job{}, Operations: []Operation{}}
	switch policy {
	case "updated":
		transaction.Policy = solve.Updated
	case "installed":
		transaction.Policy = solve.KeepInstalled
	default:
		return nil, bad("unknown policy %q", policy)
	}
	if reverses.Valid {
		reversed, err := ParseTransactionID(reverses.String)
		if err != nil {
			return nil, bad("%v", err)
		}
		transaction.Reverses = &reversed
	}
	if transaction.Status, err = statusOf(status); err != nil {
		return nil, err
	}

	jobs, err := s.db.Query("SELECT kind, target, dependents FROM tx_job WHERE tx = ?1 ORDER BY seq", id.String())
	if err != nil {
		return nil, stateError(err)
	}
	defer jobs.Close()
	for jobs.Next() {
		var kind string
		var target sql.NullString
		var dependents bool
		if err := jobs.Scan(&kind, &target, &dependents); err != nil {
			return nil, stateError(err)
		}
		var job solve.Job
		switch kind {
		case "install":
			requirement, err := orbital.ParseRequirement([]byte(target.String))
			if err != nil {
				return nil, bad("%v", err)
			}
			job = solve.Install(requirement)
		case "remove", "update":
			name, err := orbital.ParsePackageName(target.String)
			if err != nil {
				return nil, bad("%v", err)
			}
			if kind == "remove" {
				job = solve.Remove(name, solve.Dependents(dependents))
			} else {
				job = solve.Update(name)
			}
		case "upgrade":
			job = solve.Upgrade()
		default:
			return nil, bad("unknown job kind %q", kind)
		}
		transaction.Jobs = append(transaction.Jobs, job)
	}
	if err := jobs.Err(); err != nil {
		return nil, stateError(err)
	}
	jobs.Close()

	operations, err := s.db.Query(
		"SELECT change, package, requested, frozen, done FROM tx_operation WHERE tx = ?1 ORDER BY seq", id.String())
	if err != nil {
		return nil, stateError(err)
	}
	defer operations.Close()
	for operations.Next() {
		var change, text string
		var operation Operation
		if err := operations.Scan(&change, &text, &operation.Requested, &operation.Frozen, &operation.Done); err != nil {
			return nil, stateError(err)
		}
		switch Change(change) {
		case ChangeInstall, ChangeRemove:
			operation.Change = Change(change)
		default:
			return nil, bad("unknown operation %q", change)
		}
		if operation.Package, err = orbital.ParseID(text); err != nil {
			return nil, bad("%v", err)
		}
		transaction.Operations = append(transaction.Operations, operation)
	}
	if err := operations.Err(); err != nil {
		return nil, stateError(err)
	}
	return transaction, nil
}

// openOne returns the transaction id, which has to be open.
func (s *State) openOne(id TransactionID) (*Transaction, error) {
	transaction, err := s.Transaction(id)
	if err != nil {
		return nil, err
	}
	if transaction == nil {
		return nil, noSuchTransaction(id)
	}
	if transaction.Status != StatusOpen {
		return nil, invalidTransaction(id, "it is %s, not open", transaction.Status)
	}
	return transaction, nil
}

func nextOf(transaction *Transaction) int {
	return slices.IndexFunc(transaction.Operations, func(operation Operation) bool { return !operation.Done })
}

// Complete says that the first operation of an open transaction that is not
// done is done, which is the operation index, and makes what is installed
// say so too, in one write.
//
// Installing records manifest, which is the manifest of the operation's
// package. Removing takes the package out, unless another version was
// recorded in its place by an operation before this one, and takes no
// manifest: nil.
//
// It fails with [orbital.CodeNoSuchTransaction] if there is none of the id,
// and with [orbital.CodeInvalidTransaction] if it is not open, the operation
// is not the first that is not done, or the manifest is not there or not
// that of the operation's package.
func (s *State) Complete(id TransactionID, index int, manifest *orbital.Manifest) error {
	transaction, err := s.openOne(id)
	if err != nil {
		return err
	}
	switch next := nextOf(transaction); {
	case next < 0:
		return invalidTransaction(id, "every operation is already done, so operation %d cannot be completed", index)
	case next != index:
		return invalidTransaction(id, "operation %d is not the next one to complete: operation %d is", index, next)
	}
	operation := transaction.Operations[index]
	if operation.Change == ChangeInstall {
		its := false
		if manifest != nil {
			held, err := manifest.Header().ID()
			its = err == nil && held == operation.Package
		}
		if !its {
			return invalidTransaction(id, "operation %d installs %s and requires that package's manifest", index, operation.Package)
		}
	}
	return s.within(func(tx *sql.Tx) error {
		if operation.Change == ChangeInstall {
			if err := recordIn(tx, manifest, operation.Requested, operation.Frozen, id); err != nil {
				return err
			}
		} else {
			name := operation.Package.Name
			if _, err := tx.Exec("DELETE FROM package WHERE publisher = ?1 AND name = ?2 AND version = ?3",
				name.Publisher.String(), name.Name.String(), operation.Package.Version.String()); err != nil {
				return stateError(err)
			}
		}
		_, err := tx.Exec("UPDATE tx_operation SET done = 1 WHERE tx = ?1 AND seq = ?2", id.String(), index)
		return wrapState(err)
	})
}

func (s *State) close(id TransactionID, status Status) error {
	_, err := s.db.Exec("UPDATE tx SET status = ?1 WHERE id = ?2", string(status), id.String())
	return wrapState(err)
}

// Finish closes an open transaction whose operations are all done. It fails
// with [orbital.CodeNoSuchTransaction], and with
// [orbital.CodeInvalidTransaction] if it is not open or has an operation
// that is not done.
func (s *State) Finish(id TransactionID) error {
	transaction, err := s.openOne(id)
	if err != nil {
		return err
	}
	if next := nextOf(transaction); next >= 0 {
		return invalidTransaction(id, "operation %d is not done", next)
	}
	return s.close(id, StatusDone)
}

// Abandon closes an open transaction as it stands, and leaves what is
// installed as it is. It fails with [orbital.CodeNoSuchTransaction], and
// with [orbital.CodeInvalidTransaction] if it is not open.
func (s *State) Abandon(id TransactionID) error {
	if _, err := s.openOne(id); err != nil {
		return err
	}
	return s.close(id, StatusAbandoned)
}
