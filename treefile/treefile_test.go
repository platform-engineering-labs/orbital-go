package treefile_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/orbital-go/treefile"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.

type treefileOutcome struct {
	Result       string   `json:"result"`
	Said         *string  `json:"said"`
	Platform     *string  `json:"platform"`
	Security     *string  `json:"security"`
	History      *uint16  `json:"history"`
	Repositories []string `json:"repositories"`
	Packages     []string `json:"packages"`
}

func (o treefileOutcome) String() string {
	if o.Said == nil {
		return o.Result
	}
	return fmt.Sprintf("%s %s %s %s %d %q %q", o.Result, *o.Said, *o.Platform, *o.Security, *o.History, o.Repositories, o.Packages)
}

type treefileCase struct {
	Name    string          `json:"name"`
	Text    string          `json:"text"`
	Machine string          `json:"machine"`
	Expect  treefileOutcome `json:"expect"`
}

// repositoryLine is a repository as a line: its address, and then each thing
// an entry has.
func repositoryLine(entry tree.TrustEntry) string {
	orNone := func(text string, has bool) string {
		if !has {
			return "-"
		}
		return text
	}
	channels := make([]string, 0, len(entry.Channels))
	for _, channel := range entry.Channels {
		channels = append(channels, channel.String())
	}
	publish := "-"
	if entry.Publish != nil {
		publish = entry.Publish.String()
	}
	return fmt.Sprintf("%s channels=%s priority=%d prune=%d enabled=%t publish=%s fetch-credential=%s publish-credential=%s",
		entry.Address, strings.Join(channels, ","), entry.Priority, entry.Prune, entry.Enabled, publish,
		orNone(entry.FetchCredential, entry.HasFetchCredential), orNone(entry.PublishCredential, entry.HasPublishCredential))
}

func readTreefile(t *testing.T, c treefileCase) (treefileOutcome, error) {
	path := filepath.Join(t.TempDir(), "Treefile")
	if err := os.WriteFile(path, []byte(c.Text), 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := treefile.Load(t.Context(), path)
	if err != nil {
		return treefileOutcome{}, err
	}
	machine, err := orbital.ParsePlatform(c.Machine)
	if err != nil {
		return treefileOutcome{}, err
	}
	config, err := file.Config(machine)
	if err != nil {
		return treefileOutcome{}, err
	}
	part := func(text string) string {
		if text == "" {
			return "-"
		}
		return text
	}
	said := part(string(file.OS)) + "-" + part(string(file.Arch))
	platform, security := config.Platform.String(), string(config.Security)
	got := treefileOutcome{
		Result: "ok", Said: &said, Platform: &platform, Security: &security, History: &config.History,
		Repositories: []string{}, Packages: []string{},
	}
	for _, entry := range file.Repositories {
		got.Repositories = append(got.Repositories, repositoryLine(entry))
	}
	// and then those given by their short names, each of which begins with
	// its name
	for _, named := range file.Named {
		got.Repositories = append(got.Repositories, repositoryLine(named.At(repository.Address{URI: named.Name.String()})))
	}
	for _, request := range file.Packages {
		got.Packages = append(got.Packages, request.String())
	}
	return got, nil
}

func TestTreefileVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/treefiles.json", 51,
		func(c treefileCase) string { return c.Name },
		func(t *testing.T, c treefileCase) {
			got, err := readTreefile(t, c)
			if err != nil {
				got = treefileOutcome{Result: string(orbital.CodeOf(err))}
			}
			if got.String() != c.Expect.String() {
				t.Errorf("got %s, want %s (%v)", got, c.Expect, err)
			}
		})
}
