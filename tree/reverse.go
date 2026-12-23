package tree

import (
	"cmp"
	"fmt"
	"slices"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
)

// Reversing a transaction: putting back the packages it changed, as they
// were before it, where they are still as it left them.

// Reversal is what reverses a transaction.
type Reversal struct {
	// Jobs is what is asked for: for each name the transaction changed, the
	// build there was before it, or that the name not be installed.
	Jobs []solve.Job
	// Operations is the operations that do it: what installs, in the order
	// of the names, and then what removes. A package that is put back is as
	// it was, asked for and frozen.
	Operations []Operation
}

func notReversible(id TransactionID, format string, args ...any) error {
	return errorf(orbital.CodeNotReversible, "the transaction %s cannot be reversed: %s", id, fmt.Sprintf(format, args...))
}

// did is what a transaction did to one name.
type did struct {
	// before is the operation that removes what was installed before it.
	before *Operation
	// touched is whether it did anything to the name, and after the version
	// it left, or nil for none.
	touched bool
	after   *orbital.Version
}

// changedSince returns the last transaction after id that did something to
// name.
func (s *State) changedSince(id TransactionID, name orbital.PackageName) (*TransactionID, error) {
	all, err := s.Transactions()
	if err != nil {
		return nil, err
	}
	for index := len(all) - 1; index >= 0; index-- {
		later := all[index].ID
		if later == id {
			break
		}
		transaction, err := s.Transaction(later)
		if err != nil {
			return nil, err
		}
		if transaction == nil {
			continue
		}
		for _, operation := range transaction.Operations {
			if operation.Done && operation.Package.Name == name {
				return &later, nil
			}
		}
	}
	return nil, nil
}

// Reversal returns what reverses the transaction id: for each name it
// changed, what puts back the build there was before it, or takes the name
// out.
//
// Only what its operations that are done did is reversed, so one that was
// abandoned is reversed as far as it went. A transaction is reversed only
// while every package it changed is as it left it.
//
// Whether the tree's other packages allow it is not looked at here: see
// Tree.Reverse.
//
// It fails with [orbital.CodeNoSuchTransaction]; with
// [orbital.CodeInvalidTransaction] if it is open; and with
// [orbital.CodeNotReversible] if it changed nothing, or a package it changed
// was changed since, with the transaction that did.
func (s *State) Reversal(id TransactionID) (*Reversal, error) {
	transaction, err := s.Transaction(id)
	if err != nil {
		return nil, err
	}
	if transaction == nil {
		return nil, noSuchTransaction(id)
	}
	if transaction.Status == StatusOpen {
		return nil, invalidTransaction(id, "it is open, and is finished or abandoned before it is reversed")
	}
	names := map[orbital.PackageName]*did{}
	for index := range transaction.Operations {
		operation := &transaction.Operations[index]
		one := names[operation.Package.Name]
		if one == nil {
			one = &did{}
			names[operation.Package.Name] = one
		}
		if operation.Change == ChangeRemove {
			one.before = operation
		}
		if !operation.Done {
			continue
		}
		version := operation.Package.Version
		switch {
		case operation.Change == ChangeInstall:
			one.touched, one.after = true, &version
		case one.touched && one.after != nil && *one.after != version:
			// where one before it installed another version, that one
			// took its place already and stays
		default:
			one.touched, one.after = true, nil
		}
	}
	ordered := make([]orbital.PackageName, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	slices.SortFunc(ordered, func(a, b orbital.PackageName) int {
		return cmp.Or(cmp.Compare(a.Publisher.String(), b.Publisher.String()), cmp.Compare(a.Name.String(), b.Name.String()))
	})
	reversal := &Reversal{}
	var removes []Operation
	for _, name := range ordered {
		one := names[name]
		if !one.touched {
			continue
		}
		if (one.before == nil) == (one.after == nil) &&
			(one.after == nil || one.before.Package.Version == *one.after) {
			continue
		}
		record, err := s.Get(name)
		if err != nil {
			return nil, err
		}
		asLeft := (record == nil) == (one.after == nil) &&
			(record == nil || record.Manifest.Header().Version == *one.after)
		if !asLeft {
			by := ""
			later, err := s.changedSince(id, name)
			if err != nil {
				return nil, err
			}
			if later != nil {
				by = fmt.Sprintf(" by the transaction %s, which is reversed first", *later)
			}
			return nil, notReversible(id, "%s was changed since%s", name, by)
		}
		if one.before != nil {
			version := one.before.Package.Version
			requirement := orbital.Requirement{Name: name, Method: orbital.Depends, Operator: orbital.EXQ, Version: &version}
			if err := requirement.Validate(); err != nil {
				return nil, err
			}
			reversal.Jobs = append(reversal.Jobs, solve.Install(requirement))
			put := *one.before
			put.Change, put.Done = ChangeInstall, false
			reversal.Operations = append(reversal.Operations, put)
		} else {
			reversal.Jobs = append(reversal.Jobs, solve.Remove(name, solve.KeepDependents))
		}
		if one.after != nil {
			left, err := orbital.NewID(name, *one.after)
			if err != nil {
				return nil, err
			}
			removes = append(removes, RemoveOf(left))
		}
	}
	if len(reversal.Jobs) == 0 {
		return nil, notReversible(id, "it changed nothing")
	}
	reversal.Operations = append(reversal.Operations, removes...)
	return reversal, nil
}
