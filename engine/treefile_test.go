package engine_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// What reads a Treefile with Pkl is the package treefile, and the tests of
// that are there, with the vectors. Here is what needs no Pkl.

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

func TestATreefileIsWhatAFileEvaluatedTo(t *testing.T) {
	evaluated := func() map[string]any {
		return map[string]any{
			"os": "linux", "security": "offline", "history": json.Number("3"),
			"repositories": []any{map[string]any{
				"address":  "https://r.example/a.example/main",
				"channels": []any{"stable", "beta", "stable"},
				"priority": json.Number("7"),
				"enabled":  false,
			}},
			"packages": []any{"a.example/app", "a.example/lib"},
		}
	}
	file, err := engine.TreefileOf(evaluated())
	if err != nil {
		t.Fatal(err)
	}
	if file.OS != "linux" || file.Arch != "" || file.Security != tree.SecurityOffline || file.History != 3 || !file.HasHistory {
		t.Errorf("%+v", file)
	}
	if len(file.Repositories) != 1 || repositoryLine(file.Repositories[0]) !=
		"https://r.example/a.example/main channels=beta,stable priority=7 prune=0 enabled=false publish=- fetch-credential=- publish-credential=-" {
		t.Errorf("repositories: %+v", file.Repositories)
	}
	if len(file.Packages) != 2 || file.Packages[0].String() != "a.example/app" || file.Packages[1].String() != "a.example/lib" {
		t.Errorf("packages: %v", file.Packages)
	}
	// what a file does not say is not said
	if file, err := engine.TreefileOf(map[string]any{}); err != nil || file.OS != "" || file.Arch != "" ||
		file.Security != "" || file.HasHistory || len(file.Repositories) != 0 || len(file.Packages) != 0 {
		t.Errorf("one that says nothing: %+v %v", file, err)
	}
	for what, change := range map[string]func(map[string]any){
		"invalid Treefile: `os` in the Treefile must be a string":                                                             func(said map[string]any) { said["os"] = true },
		"invalid Treefile: `security` must be `default` or `offline`, found \"none\"":                                         func(said map[string]any) { said["security"] = "none" },
		"invalid Treefile: `history` in the Treefile must be an integer from 0 to 65535":                                      func(said map[string]any) { said["history"] = json.Number("65536") },
		"invalid Treefile: `repositories` in the Treefile must be a listing":                                                  func(said map[string]any) { said["repositories"] = "one" },
		"invalid Treefile: a repository must be an object":                                                                    func(said map[string]any) { said["repositories"] = []any{"one"} },
		"invalid Treefile: a repository is given an `address`, where it is, or a `name`, its short name `publisher/reponame`": func(said map[string]any) { said["repositories"] = []any{map[string]any{}} },
		"invalid Treefile: `packages` in the Treefile must be a listing of strings":                                           func(said map[string]any) { said["packages"] = []any{true} },
		"invalid Treefile: package \"app\" must include its publisher, as publisher/name":                                     func(said map[string]any) { said["packages"] = []any{"app"} },
		"invalid Treefile: package a.example/app is listed more than once":                                                    func(said map[string]any) { said["packages"] = []any{"a.example/app", "a.example/app"} },
		"invalid Treefile: unknown field \"more\" in the Treefile":                                                            func(said map[string]any) { said["more"] = "x" },
		"invalid Treefile: `os` and `arch` must name a specific operating system and architecture, not `all`":                 func(said map[string]any) { said["arch"] = "all" },
	} {
		said := evaluated()
		change(said)
		if _, err := engine.TreefileOf(said); orbital.CodeOf(err) != "invalid-treefile" || err.Error() != what {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := engine.TreefileOf("text"); orbital.CodeOf(err) != "invalid-treefile" || err.Error() != "invalid Treefile: the Treefile must be an object" {
		t.Errorf("not an object: %v", err)
	}
}
