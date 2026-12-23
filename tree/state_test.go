package tree_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.

type stateStep struct {
	Op        string   `json:"op"`
	Manifest  *string  `json:"manifest"`
	Requested bool     `json:"requested"`
	By        *string  `json:"by"`
	Package   *string  `json:"package"`
	Path      *string  `json:"path"`
	Manifests []string `json:"manifests"`
	Leaving   []string `json:"leaving"`

	Jobs       []string `json:"jobs"`
	Policy     *string  `json:"policy"`
	Reverses   *string  `json:"reverses"`
	Operations []string `json:"operations"`
	Index      *int     `json:"index"`

	Repo  *stateRepo `json:"repo"`
	Trust *string    `json:"trust"`
}

type stateRepo struct {
	Address           string   `json:"address"`
	Shorthand         bool     `json:"shorthand"`
	Publish           *string  `json:"publish"`
	Channels          []string `json:"channels"`
	Priority          uint32   `json:"priority"`
	Prune             uint32   `json:"prune"`
	Disabled          bool     `json:"disabled"`
	FetchCredential   *string  `json:"fetch_credential"`
	PublishCredential *string  `json:"publish_credential"`
}

func (r stateRepo) entry() (tree.TrustEntry, error) {
	address, err := repository.ParseAddress(r.Address)
	if err != nil {
		return tree.TrustEntry{}, err
	}
	entry := tree.TrustEntry{
		Address: address, Shorthand: r.Shorthand, Priority: r.Priority, Prune: r.Prune, Enabled: !r.Disabled,
	}
	if r.Publish != nil {
		publish, err := repository.ParseAddress(*r.Publish)
		if err != nil {
			return tree.TrustEntry{}, err
		}
		entry.Publish = &publish
	}
	for _, text := range r.Channels {
		channel, err := repository.ParseChannel(text)
		if err != nil {
			return tree.TrustEntry{}, err
		}
		entry.Channels = append(entry.Channels, channel)
	}
	if r.FetchCredential != nil {
		entry.FetchCredential, entry.HasFetchCredential = *r.FetchCredential, true
	}
	if r.PublishCredential != nil {
		entry.PublishCredential, entry.HasPublishCredential = *r.PublishCredential, true
	}
	return entry, nil
}

func repoOf(entry tree.TrustEntry) stateRepo {
	out := stateRepo{
		Address: entry.Address.URI, Shorthand: entry.Shorthand, Channels: []string{},
		Priority: entry.Priority, Prune: entry.Prune, Disabled: !entry.Enabled,
	}
	if entry.Publish != nil {
		out.Publish = &entry.Publish.URI
	}
	for _, channel := range entry.Channels {
		out.Channels = append(out.Channels, channel.String())
	}
	if entry.HasFetchCredential {
		out.FetchCredential = &entry.FetchCredential
	}
	if entry.HasPublishCredential {
		out.PublishCredential = &entry.PublishCredential
	}
	return out
}

type stateLogged struct {
	ID         string   `json:"id"`
	Status     string   `json:"status"`
	Policy     string   `json:"policy"`
	Reverses   *string  `json:"reverses"`
	Jobs       []string `json:"jobs"`
	Operations []string `json:"operations"`
}

func jobOf(t *testing.T, text string) solve.Job {
	kind, target, _ := strings.Cut(text, " ")
	name := func() orbital.PackageName {
		name, err := orbital.ParsePackageName(target)
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	switch kind {
	case "install":
		requirement, err := orbital.ParseRequirement([]byte(target))
		if err != nil {
			t.Fatal(err)
		}
		return solve.Install(requirement)
	case "remove":
		return solve.Remove(name(), solve.KeepDependents)
	case "remove-with-dependents":
		return solve.Remove(name(), solve.RemoveDependents)
	case "update":
		return solve.Update(name())
	case "upgrade":
		return solve.Upgrade()
	}
	t.Fatalf("unknown job %s", text)
	return solve.Job{}
}

func jobText(t *testing.T, job solve.Job) string {
	switch job.Kind {
	case solve.JobInstall:
		text, err := job.Requirement.JSON()
		if err != nil {
			t.Fatal(err)
		}
		return "install " + string(text)
	case solve.JobRemove:
		if job.Dependents {
			return "remove-with-dependents " + job.Name.String()
		}
		return "remove " + job.Name.String()
	case solve.JobUpdate:
		return "update " + job.Name.String()
	}
	return "upgrade"
}

func logged(t *testing.T, transaction *tree.Transaction) stateLogged {
	out := stateLogged{
		ID:         transaction.ID.String(),
		Status:     string(transaction.Status),
		Policy:     "updated",
		Jobs:       []string{},
		Operations: []string{},
	}
	if transaction.Policy == solve.KeepInstalled {
		out.Policy = "installed"
	}
	if transaction.Reverses != nil {
		text := transaction.Reverses.String()
		out.Reverses = &text
	}
	for _, job := range transaction.Jobs {
		out.Jobs = append(out.Jobs, jobText(t, job))
	}
	for _, operation := range transaction.Operations {
		text := string(operation.Change) + " " + operation.Package.String()
		if operation.Requested {
			text += " asked"
		}
		if operation.Frozen {
			text += " frozen"
		}
		if operation.Done {
			text += " done"
		}
		out.Operations = append(out.Operations, text)
	}
	return out
}

type stateHeld struct {
	ID        string `json:"id"`
	Requested bool   `json:"requested"`
	Frozen    bool   `json:"frozen"`
	By        string `json:"by"`
}

type stateCase struct {
	Name   string      `json:"name"`
	Steps  []stateStep `json:"steps"`
	Expect struct {
		Steps     []string    `json:"steps"`
		Installed []stateHeld `json:"installed"`
		// absent where there is none
		Transactions []stateLogged `json:"transactions"`
		Repositories []stateRepo   `json:"repositories"`
	} `json:"expect"`
}

func (s stateStep) run(t *testing.T, state *tree.State) (string, error) {
	name := func() orbital.PackageName {
		name, err := orbital.ParsePackageName(*s.Package)
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	flag := func(changed bool, err error) (string, error) {
		if changed {
			return "changed", err
		}
		return "same", err
	}
	listed := func(items []string, between string) string {
		if len(items) == 0 {
			return "none"
		}
		return strings.Join(items, between)
	}
	switch s.Op {
	case "record":
		manifest, err := orbital.ParseManifest([]byte(*s.Manifest))
		if err != nil {
			return "", err
		}
		by, err := tree.ParseTransactionID(*s.By)
		if err != nil {
			return "", err
		}
		return "ok", state.Record(manifest, s.Requested, by)
	case "forget":
		_, err := state.Forget(name())
		return "ok", err
	case "freeze":
		return flag(state.SetFrozen(name(), true))
	case "thaw":
		return flag(state.SetFrozen(name(), false))
	case "ask":
		return flag(state.SetRequested(name(), true))
	case "unask":
		return flag(state.SetRequested(name(), false))
	case "owners":
		path, err := orbital.ParseTreePath(*s.Path)
		if err != nil {
			return "", err
		}
		owners, err := state.Owners(path)
		var items []string
		for _, owner := range owners {
			items = append(items, owner.Package.String()+" "+string(owner.Kind))
		}
		return listed(items, ", "), err
	case "needs":
		var leaving []orbital.PackageName
		for _, text := range s.Leaving {
			name, err := orbital.ParsePackageName(text)
			if err != nil {
				t.Fatal(err)
			}
			leaving = append(leaving, name)
		}
		needed, err := state.Needs(*s.Path, leaving)
		if needed {
			return "yes", err
		}
		return "no", err
	case "clashes":
		var incoming []*orbital.Manifest
		for _, text := range s.Manifests {
			manifest, err := orbital.ParseManifest([]byte(text))
			if err != nil {
				return "", err
			}
			incoming = append(incoming, manifest)
		}
		var leaving []orbital.PackageName
		for _, text := range s.Leaving {
			name, err := orbital.ParsePackageName(text)
			if err != nil {
				t.Fatal(err)
			}
			leaving = append(leaving, name)
		}
		clashes, err := state.Clashes(incoming, leaving)
		var items []string
		for _, clash := range clashes {
			items = append(items, clash.String())
		}
		return listed(items, " | "), err
	}
	by := func() (tree.TransactionID, error) { return tree.ParseTransactionID(*s.By) }
	switch s.Op {
	case "begin":
		var jobs []solve.Job
		for _, text := range s.Jobs {
			jobs = append(jobs, jobOf(t, text))
		}
		var operations []tree.Operation
		for _, text := range s.Operations {
			words := strings.Split(text, " ")
			id, err := orbital.ParseID(words[1])
			if err != nil {
				return "", err
			}
			if words[0] == "install" {
				operations = append(operations, tree.InstallOf(id, len(words) > 2 && words[2] == "asked"))
			} else {
				operations = append(operations, tree.RemoveOf(id))
			}
		}
		policy := solve.Updated
		if s.Policy != nil && *s.Policy == "installed" {
			policy = solve.KeepInstalled
		}
		var reverses *tree.TransactionID
		if s.Reverses != nil {
			id, err := tree.ParseTransactionID(*s.Reverses)
			if err != nil {
				return "", err
			}
			reverses = &id
		}
		id, err := by()
		if err != nil {
			return "", err
		}
		return "ok", state.Begin(id, jobs, policy, reverses, operations)
	case "complete":
		var manifest *orbital.Manifest
		if s.Manifest != nil {
			parsed, err := orbital.ParseManifest([]byte(*s.Manifest))
			if err != nil {
				return "", err
			}
			manifest = parsed
		}
		id, err := by()
		if err != nil {
			return "", err
		}
		return "ok", state.Complete(id, *s.Index, manifest)
	case "finish", "abandon":
		id, err := by()
		if err != nil {
			return "", err
		}
		if s.Op == "finish" {
			return "ok", state.Finish(id)
		}
		return "ok", state.Abandon(id)
	case "add-repo", "update-repo":
		entry, err := s.Repo.entry()
		if err != nil {
			return "", err
		}
		if s.Op == "add-repo" {
			return "ok", state.AddRepository(entry)
		}
		return "ok", state.UpdateRepository(entry)
	case "remove-repo":
		publisher, name, _ := strings.Cut(*s.Path, "/")
		domain, err := opki.ParseDomain(publisher)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := orbital.ParseName(name)
		if err != nil {
			return "", err
		}
		_, err = state.RemoveRepository(repository.RepositoryName{Publisher: domain, Name: parsed})
		return "ok", err
	case "set-trust":
		trust, err := opki.ParseDomainTrust([]byte(*s.Trust))
		if err != nil {
			t.Fatal(err)
		}
		return "ok", state.SetTrust(trust)
	case "trust":
		domain, err := opki.ParseDomain(*s.Path)
		if err != nil {
			t.Fatal(err)
		}
		trust, err := state.Trust(domain)
		if err != nil || trust == nil {
			return "none", err
		}
		return string(trust.JSON()), nil
	case "unfinished":
		open, err := state.Unfinished()
		if err != nil || open == nil {
			return "none", err
		}
		return open.String(), nil
	}
	t.Fatalf("unknown step %s", s.Op)
	return "", nil
}

func TestStateVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/state.json", 33,
		func(c stateCase) string { return c.Name },
		func(t *testing.T, c stateCase) {
			path := filepath.Join(t.TempDir(), "state.db")
			state, err := tree.OpenState(path, tree.Writable)
			if err != nil {
				t.Fatal(err)
			}
			for index, step := range c.Steps {
				got, err := step.run(t, state)
				if err != nil {
					got = codeOf(err)
				}
				if got != c.Expect.Steps[index] {
					t.Errorf("step %d, %s:\n got %s\nwant %s", index, step.Op, got, c.Expect.Steps[index])
				}
			}
			// what is read is what the file holds once it is closed
			if err := state.Close(); err != nil {
				t.Fatal(err)
			}
			state, err = tree.OpenState(path, tree.ReadOnly)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			installed, err := state.Installed()
			if err != nil {
				t.Fatal(err)
			}
			held := []stateHeld{}
			for _, one := range installed {
				record, err := state.Get(one.Header.PackageName())
				if err != nil || record == nil {
					t.Fatalf("%s: %v %v", one.Header.PackageName(), record, err)
				}
				if record.Requested != one.Requested || record.Frozen != one.Frozen {
					t.Errorf("%s: the record and the list differ", one.Header.PackageName())
				}
				id, err := one.Header.ID()
				if err != nil {
					t.Fatal(err)
				}
				held = append(held, stateHeld{id.String(), one.Requested, one.Frozen, record.InstalledBy.String()})
			}
			if len(held) != len(c.Expect.Installed) {
				t.Fatalf("installed:\n got %v\nwant %v", held, c.Expect.Installed)
			}
			for index := range held {
				if held[index] != c.Expect.Installed[index] {
					t.Errorf("installed %d:\n got %v\nwant %v", index, held[index], c.Expect.Installed[index])
				}
			}
			entries, err := state.Repositories()
			if err != nil {
				t.Fatal(err)
			}
			repositories := []stateRepo{}
			for _, entry := range entries {
				repositories = append(repositories, repoOf(entry))
			}
			want := c.Expect.Repositories
			if want == nil {
				want = []stateRepo{}
			}
			if !reflect.DeepEqual(repositories, want) {
				t.Errorf("the trust list:\n got %+v\nwant %+v", repositories, want)
			}
			listed, err := state.Transactions()
			if err != nil {
				t.Fatal(err)
			}
			if len(listed) != len(c.Expect.Transactions) {
				t.Fatalf("%d transactions, and not %d", len(listed), len(c.Expect.Transactions))
			}
			for index, one := range listed {
				transaction, err := state.Transaction(one.ID)
				if err != nil || transaction == nil || transaction.Status != one.Status {
					t.Fatalf("%s: %v %v", one.ID, transaction, err)
				}
				if got, want := logged(t, transaction), c.Expect.Transactions[index]; !reflect.DeepEqual(got, want) {
					t.Errorf("transaction %d:\n got %+v\nwant %+v", index, got, want)
				}
			}
		})
}

func TestADatabaseIsReadByEverybodyAndMadeOnlyToBeChanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	// one that is not there is not made to be read
	if _, err := tree.OpenState(path, tree.ReadOnly); codeOf(err) != "io" {
		t.Fatalf("to read what is not there: %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("it was made")
	}
	state, err := tree.OpenState(path, tree.Writable)
	if err != nil {
		t.Fatal(err)
	}
	state.Close()
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
		t.Errorf("mode %o", info.Mode().Perm())
	}
	// and nothing is beside it once it is closed
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("%d files", len(entries))
	}
	// what only reads does not change it
	reader, err := tree.OpenState(path, tree.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	name, _ := orbital.ParsePackageName("a.example/app")
	if _, err := reader.Forget(name); codeOf(err) != "not-installed" {
		t.Errorf("forget: %v", err)
	}
	manifest, err := orbital.ParseManifest([]byte(`{"v":1,"name":"app","version":"1.0.0_20261221T093000Z","publisher":"a.example","arch":"arm64","os":"linux","summary":"","description":"","requirements":[],"metadata":{},"actions":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	by, _ := tree.ParseTransactionID("3NnzQ7g1lKPBDW6SDpUWZGSOIGd")
	if err := reader.Record(manifest, false, by); codeOf(err) != "database" {
		t.Errorf("record, reading: %v", err)
	}
	reader.Close()
	// a file that is not a tree's database is not taken for one
	os.WriteFile(path, []byte("not a database, and long enough to be read as one"), 0o644)
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		if _, err := tree.OpenState(path, access); codeOf(err) != "invalid-tree" {
			t.Errorf("not a database: %v", err)
		}
	}
}
