package solve_test

import (
	"errors"
	"slices"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.
// The expected result of each case is worked out by hand from the rules.

type solveCase struct {
	Name string `json:"name"`
	Host string `json:"host"`
	Pool []struct {
		Header   string `json:"header"`
		Priority uint32 `json:"priority"`
	} `json:"pool"`
	Installed []struct {
		Header    string `json:"header"`
		Frozen    bool   `json:"frozen"`
		Requested bool   `json:"requested"`
	} `json:"installed"`
	Jobs []struct {
		Job        string `json:"job"`
		Package    string `json:"package"`
		Dependents bool   `json:"dependents"`
	} `json:"jobs"`
	Policy string  `json:"policy"`
	Limit  *uint64 `json:"limit"`
	Exact  bool    `json:"exact"`
	Expect struct {
		Result  string   `json:"result"`
		Install []string `json:"install"`
		Remove  []string `json:"remove"`
		Reasons []string `json:"reasons"`
		Minimal *bool    `json:"minimal"`
	} `json:"expect"`
}

func (c solveCase) solve() (*solve.Solution, error) {
	host, err := orbital.ParsePlatform(c.Host)
	if err != nil {
		return nil, err
	}
	pool, err := solve.NewPool(host)
	if err != nil {
		return nil, err
	}
	for _, offered := range c.Pool {
		header, err := orbital.ParseHeader([]byte(offered.Header))
		if err != nil {
			return nil, err
		}
		if _, err := pool.Add(header, offered.Priority); err != nil {
			return nil, err
		}
	}
	var installed []solve.Installed
	for _, held := range c.Installed {
		header, err := orbital.ParseHeader([]byte(held.Header))
		if err != nil {
			return nil, err
		}
		installed = append(installed, solve.Installed{Header: header, Frozen: held.Frozen, Requested: held.Requested})
	}
	var jobs []solve.Job
	for _, asked := range c.Jobs {
		switch asked.Job {
		case "install":
			request, err := orbital.ParseRequest(asked.Package)
			if err != nil {
				return nil, err
			}
			name, ok := request.Reference.PackageName()
			if !ok {
				panic("a request of the cases has a publisher")
			}
			jobs = append(jobs, solve.Install(request.Requirement(name)))
		case "remove", "update":
			name, err := orbital.ParsePackageName(asked.Package)
			if err != nil {
				return nil, err
			}
			if asked.Job == "remove" {
				jobs = append(jobs, solve.Remove(name, solve.Dependents(asked.Dependents)))
			} else {
				jobs = append(jobs, solve.Update(name))
			}
		case "upgrade":
			jobs = append(jobs, solve.Upgrade())
		default:
			panic("unknown job " + asked.Job)
		}
	}
	options := solve.Options{MaxDecisions: c.Limit, Exact: c.Exact}
	switch c.Policy {
	case "updated":
	case "installed":
		options.Policy = solve.KeepInstalled
	default:
		panic("unknown policy " + c.Policy)
	}
	return solve.Solve(pool, installed, jobs, options)
}

func texts[T interface{ String() string }](values []T) []string {
	out := make([]string, len(values))
	for index, value := range values {
		out[index] = value.String()
	}
	return out
}

func TestSolveVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/solve.json", 82,
		func(c solveCase) string { return c.Name },
		func(t *testing.T, c solveCase) {
			solution, err := c.solve()
			if err != nil {
				if code := orbital.CodeOf(err); code != c.Expect.Result {
					t.Fatalf("got %s, want %s (error: %v)", code, c.Expect.Result, err)
				}
				if c.Expect.Result != string(orbital.CodeUnsolvable) {
					return
				}
				var failure *orbital.Error
				if !errors.As(err, &failure) {
					t.Fatalf("not an orbital error: %v", err)
				}
				if got := texts(failure.Reasons); !slices.Equal(got, c.Expect.Reasons) {
					t.Errorf("reasons: got %q, want %q", got, c.Expect.Reasons)
				}
				if c.Expect.Minimal == nil || failure.Minimal != *c.Expect.Minimal {
					t.Errorf("minimal: got %v", failure.Minimal)
				}
				return
			}
			if c.Expect.Result != "ok" {
				t.Fatalf("got ok, want %s", c.Expect.Result)
			}
			if got := texts(solution.Install); !slices.Equal(got, c.Expect.Install) {
				t.Errorf("install: got %q, want %q", got, c.Expect.Install)
			}
			if got := texts(solution.Remove); !slices.Equal(got, c.Expect.Remove) {
				t.Errorf("remove: got %q, want %q", got, c.Expect.Remove)
			}
		})
}

func TestPoolRefusesAHostThatIsNotAMachine(t *testing.T) {
	host, err := orbital.ParsePlatform("linux-all")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := solve.NewPool(host); !errors.Is(err, orbital.CodeInvalidPlatform) {
		t.Fatalf("got %v", err)
	}
}

func TestAJobToInstallIsHeldToTheRulesOfARequirement(t *testing.T) {
	host, err := orbital.ParsePlatform("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := solve.NewPool(host)
	if err != nil {
		t.Fatal(err)
	}
	name, err := orbital.ParsePackageName("a.example/app")
	if err != nil {
		t.Fatal(err)
	}
	// an operator that needs a version, and none
	asked := orbital.Requirement{Name: name, Method: orbital.Depends, Operator: orbital.GTE}
	if _, err := solve.Solve(pool, nil, []solve.Job{solve.Install(asked)}, solve.DefaultOptions()); !errors.Is(err, orbital.CodeInvalidRequirement) {
		t.Fatalf("got %v", err)
	}
}

func TestWhatCannotBeSolvedIsSaidInWords(t *testing.T) {
	host, err := orbital.ParsePlatform("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := solve.NewPool(host)
	if err != nil {
		t.Fatal(err)
	}
	name, err := orbital.ParsePackageName("a.example/ghost")
	if err != nil {
		t.Fatal(err)
	}
	// nothing has the name: the job is said as what it asks, and not by its place
	asked := orbital.Requirement{Name: name, Method: orbital.Depends, Operator: orbital.Any}
	_, err = solve.Solve(pool, nil, []solve.Job{solve.Install(asked)}, solve.DefaultOptions())
	want := "cannot resolve dependencies: a.example/ghost was requested for install, but no available package satisfies that"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v", err)
	}
	// the form a program reads is as it was
	var failure *orbital.Error
	if !errors.As(err, &failure) || len(failure.Reasons) != 1 || failure.Reasons[0].String() != "job 0" {
		t.Fatalf("%+v", failure)
	}
}
