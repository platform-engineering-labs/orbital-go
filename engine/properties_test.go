package engine_test

import (
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.

type propertiesCase struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Path       string `json:"path"`
	Properties []struct {
		Name   string `json:"name"`
		Member string `json:"member"`
		Kind   string `json:"kind"`
	} `json:"properties"`
	Values map[string]string `json:"values"`
	Expect struct {
		Result string  `json:"result"`
		Text   *string `json:"text"`
	} `json:"expect"`
}

func TestTreefilePropertiesVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/treefile_properties.json", 28,
		func(c propertiesCase) string { return c.Name },
		func(t *testing.T, c propertiesCase) {
			var text string
			var err error
			switch c.Kind {
			case "uri":
				text = engine.ModuleURI(c.Path)
			case "ask":
				text = engine.AskingModule(c.Path)
			case "amend":
				var properties []engine.Property
				for _, one := range c.Properties {
					properties = append(properties, engine.Property{Name: one.Name, Member: one.Member, Kind: engine.PropertyKind(one.Kind)})
				}
				text, err = engine.AmendingModule(c.Path, properties, c.Values)
			default:
				t.Fatalf("unknown kind %s", c.Kind)
			}
			result := "ok"
			if err != nil {
				result = orbital.CodeOf(err)
			}
			if result != c.Expect.Result {
				t.Fatalf("got %s (%v), want %s", result, err, c.Expect.Result)
			}
			if c.Expect.Text != nil && text != *c.Expect.Text {
				t.Errorf("wrote:\n%s\nwant:\n%s", text, *c.Expect.Text)
			}
		})
}
