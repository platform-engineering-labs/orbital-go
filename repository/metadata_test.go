package repository_test

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.
// The expected result of each case is worked out by hand from the rules.

type metadataStep struct {
	Op         string   `json:"op"`
	Header     string   `json:"header"`
	Signatures []string `json:"signatures"`
	Size       uint64   `json:"size"`
	Channels   []string `json:"channels"`
	ID         string   `json:"id"`
	Channel    string   `json:"channel"`
	Count      uint32   `json:"count"`
}

type metadataListed struct {
	ID         string   `json:"id"`
	Channels   []string `json:"channels"`
	Size       uint64   `json:"size"`
	Signatures int      `json:"signatures"`
}

type metadataCase struct {
	Name       string         `json:"name"`
	Repository string         `json:"repository"`
	Platform   string         `json:"platform"`
	Steps      []metadataStep `json:"steps"`
	Read       []string       `json:"read"`
	Expect     struct {
		Steps    []string          `json:"steps"`
		Read     string            `json:"read"`
		Entries  *[]metadataListed `json:"entries"`
		Channels []string          `json:"channels"`
		Yanked   []string          `json:"yanked"`
	} `json:"expect"`
}

func removedText(ids []orbital.ID) string {
	text := "removed"
	for _, id := range ids {
		text += " " + id.String()
	}
	return text
}

func (s metadataStep) run(metadata *repository.Metadata) (string, error) {
	switch s.Op {
	case "add":
		header, err := orbital.ParseHeader([]byte(s.Header))
		if err != nil {
			return "", err
		}
		var signatures []*orbital.Signature
		for _, text := range s.Signatures {
			signature, err := orbital.ParseSignature([]byte(text))
			if err != nil {
				return "", err
			}
			signatures = append(signatures, signature)
		}
		var channels []repository.Channel
		for _, text := range s.Channels {
			channel, err := repository.ParseChannel(text)
			if err != nil {
				return "", err
			}
			channels = append(channels, channel)
		}
		added, err := metadata.Add(header, signatures, s.Size, channels)
		if err != nil {
			return "", err
		}
		if added {
			return "new", nil
		}
		return "had", nil
	case "prune":
		pruned, err := metadata.Prune(s.Count)
		removed := pruned.Removed
		return removedText(removed), err
	}
	id, err := orbital.ParseID(s.ID)
	if err != nil {
		return "", err
	}
	if s.Op == "yank" {
		removed, err := metadata.Yank(id)
		return removedText(removed), err
	}
	channel, err := repository.ParseChannel(s.Channel)
	if err != nil {
		return "", err
	}
	switch s.Op {
	case "channel-add":
		added, err := metadata.AddToChannel(id, channel)
		if err != nil {
			return "", err
		}
		if added {
			return "added", nil
		}
		return "had", nil
	case "channel-remove":
		taken, err := metadata.RemoveFromChannel(id, channel)
		return removedText(taken.Removed), err
	}
	panic("unknown step " + s.Op)
}

func strings_[T interface{ String() string }](values []T) []string {
	out := make([]string, len(values))
	for index, value := range values {
		out[index] = value.String()
	}
	return out
}

func TestMetadataVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/metadata.json", 37,
		func(c metadataCase) string { return c.Name },
		func(t *testing.T, c metadataCase) {
			whose, err := orbital.ParsePackageName(c.Repository)
			if err != nil {
				t.Fatal(err)
			}
			platform, err := orbital.ParsePlatform(c.Platform)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "metadata.db")
			metadata, err := repository.CreateMetadata(path, repository.RepositoryName{Publisher: whose.Publisher, Name: whose.Name}, platform)
			if err != nil {
				t.Fatal(err)
			}
			var steps []string
			for _, step := range c.Steps {
				gave, err := step.run(metadata)
				if err != nil {
					gave = orbital.CodeOf(err)
					if gave == "" {
						t.Fatalf("an error with no code: %v", err)
					}
				}
				steps = append(steps, gave)
			}
			if !slices.Equal(steps, c.Expect.Steps) {
				t.Errorf("steps: got %q, want %q", steps, c.Expect.Steps)
			}
			// what is read is what the file holds once it is closed
			if err := metadata.Close(); err != nil {
				t.Fatal(err)
			}
			if entries, _ := filepath.Glob(path + "*"); len(entries) != 1 {
				t.Errorf("beside the file: %q", entries)
			}
			metadata, err = repository.OpenMetadataReadOnly(path)
			if err != nil {
				t.Fatal(err)
			}
			defer metadata.Close()

			read := func() ([]metadataListed, error) {
				var channels []repository.Channel
				for _, text := range c.Read {
					channel, err := repository.ParseChannel(text)
					if err != nil {
						return nil, err
					}
					channels = append(channels, channel)
				}
				entries, err := metadata.Entries(channels)
				if err != nil {
					return nil, err
				}
				listed := []metadataListed{}
				for _, entry := range entries {
					id, _ := entry.Header.ID()
					listed = append(listed, metadataListed{
						ID: id.String(), Channels: strings_(entry.Channels),
						Size: entry.Size, Signatures: len(entry.Signatures),
					})
				}
				return listed, nil
			}
			listed, err := read()
			switch {
			case err != nil:
				if code := orbital.CodeOf(err); code != c.Expect.Read {
					t.Errorf("read: got %s, want %s (%v)", code, c.Expect.Read, err)
				}
			case c.Expect.Read != "ok" || c.Expect.Entries == nil:
				t.Errorf("read: got ok, want %s", c.Expect.Read)
			case !slices.EqualFunc(listed, *c.Expect.Entries, func(a, b metadataListed) bool {
				return a.ID == b.ID && a.Size == b.Size && a.Signatures == b.Signatures && slices.Equal(a.Channels, b.Channels)
			}):
				t.Errorf("entries: got %v, want %v", listed, *c.Expect.Entries)
			}
			channels, err := metadata.Channels()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings_(channels); strings.Join(got, ",") != strings.Join(c.Expect.Channels, ",") {
				t.Errorf("channels: got %q, want %q", got, c.Expect.Channels)
			}
			yanked, err := metadata.Yanked()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings_(yanked); strings.Join(got, ",") != strings.Join(c.Expect.Yanked, ",") {
				t.Errorf("yanked: got %q, want %q", got, c.Expect.Yanked)
			}
		})
}

func TestMetadataIsNotChangedWhenItIsReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metadata.db")
	whose, _ := orbital.ParsePackageName("a.example/main")
	platform, _ := orbital.ParsePlatform("linux-arm64")
	metadata, err := repository.CreateMetadata(path, repository.RepositoryName{Publisher: whose.Publisher, Name: whose.Name}, platform)
	if err != nil {
		t.Fatal(err)
	}
	metadata.Close()
	if _, err := repository.CreateMetadata(path, repository.RepositoryName{Publisher: whose.Publisher, Name: whose.Name}, platform); !errors.Is(err, orbital.CodeIO) {
		t.Errorf("made over a file: %v", err)
	}
	if _, err := repository.OpenMetadata(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, orbital.CodeIO) {
		t.Errorf("a file that is not there: %v", err)
	}
}
