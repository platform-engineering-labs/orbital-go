package repository_test

import (
	"strings"
	"testing"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

type addressOutcome struct {
	Result     string  `json:"result"`
	Kind       *string `json:"kind"`
	URI        *string `json:"uri"`
	Repository *string `json:"repository"`
}

func (o addressOutcome) String() string {
	text := o.Result
	for _, part := range []*string{o.Kind, o.URI, o.Repository} {
		if part == nil {
			text += " -"
		} else {
			text += " " + *part
		}
	}
	return text
}

type addressCase struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Records []struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	} `json:"records"`
	Expect addressOutcome `json:"expect"`
}

func foundAddress(address repository.Address) addressOutcome {
	kind, repo := string(address.Kind), address.Publisher.String()+"/"+address.Name.String()
	return addressOutcome{Result: "ok", Kind: &kind, URI: &address.URI, Repository: &repo}
}

func (c addressCase) run() (addressOutcome, error) {
	switch c.Kind {
	case "address":
		address, err := repository.ParseAddress(c.Text)
		if err != nil {
			return addressOutcome{}, err
		}
		return foundAddress(address), nil
	case "named":
		named, err := repository.ParseNamed(c.Text)
		if err != nil {
			return addressOutcome{}, err
		}
		if named.Address != nil {
			return foundAddress(*named.Address), nil
		}
		kind, repo := "shorthand", named.Publisher.String()+"/"+named.Name.String()
		return addressOutcome{Result: "ok", Kind: &kind, Repository: &repo}, nil
	case "find":
		wanted, err := orbital.ParsePackageName(c.Text)
		if err != nil {
			panic(err)
		}
		var records []opki.Repo
		for _, record := range c.Records {
			records = append(records, opki.Repo{Name: record.Name, URI: record.URI})
		}
		address, err := repository.Find(repository.RepositoryName{Publisher: wanted.Publisher, Name: wanted.Name}, records)
		if err != nil {
			return addressOutcome{}, err
		}
		return foundAddress(address), nil
	}
	panic("unknown kind " + c.Kind)
}

func TestAddressVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/addresses.json", 45,
		func(c addressCase) string { return c.Name },
		func(t *testing.T, c addressCase) {
			got, err := c.run()
			if err != nil {
				got = addressOutcome{Result: orbital.CodeOf(err)}
			}
			if got.String() != c.Expect.String() {
				t.Errorf("got %s, want %s (%v)", got, c.Expect, err)
			}
		})
}

func TestASecretInAURIIsNotSaidBack(t *testing.T) {
	for _, text := range []string{
		"https://user:hunter2@hub.example/a.example/main",
		"s3://AKIDEXAMPLE:hunter2@bucket/a.example/main",
	} {
		_, err := repository.ParseAddress(text)
		if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "AKID") {
			t.Errorf("%v", err)
		}
	}
	paths := map[string]string{
		"file:///srv/repos/a.example/main":    "/srv/repos/a.example/main",
		"file://localhost/srv/a.example/main": "/srv/a.example/main",
		"s3://bucket/a.example/main":          "",
	}
	for text, want := range paths {
		address, err := repository.ParseAddress(text)
		if err != nil || address.Path() != want {
			t.Errorf("%s: %q, %v", text, address.Path(), err)
		}
	}
}
