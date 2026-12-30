package engine_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// A tree's intent: Treefiles laid one over another, what they come to
// written out as a Treefile, and as a tree's database has it. No Pkl is
// evaluated: each Treefile is given as it evaluates.

type intentCase struct {
	Name string `json:"name"`
	// Said is Treefiles, each as it evaluates: the first, and each that is
	// laid over what came before it, in order.
	Said []json.RawMessage `json:"said"`
	// Properties is what the properties came to, each name, type and value.
	Properties [][3]string `json:"properties"`
	Expect     struct {
		Result string          `json:"result"`
		Value  json.RawMessage `json:"value"`
		Pkl    *string         `json:"pkl"`
		Rows   [][4]string     `json:"rows"`
	} `json:"expect"`
}

// evaluatedFrom is what text says as a Treefile evaluates: an object whose
// numbers are json.Number.
func evaluatedFrom(t *testing.T, text []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// sameIntent reports whether two intents say the same.
func sameIntent(a, b *engine.Intent) bool {
	return a.Said.Equal(b.Said) && slices.Equal(a.Properties, b.Properties) && slices.Equal(a.Layers, b.Layers)
}

func TestIntentVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/intents.json", 9,
		func(c intentCase) string { return c.Name },
		func(t *testing.T, c intentCase) {
			came := func() (*engine.Intent, *tree.RecordedIntent, error) {
				whole := &engine.Treefile{}
				for _, one := range c.Said {
					file, err := engine.TreefileOf(evaluatedFrom(t, one))
					if err != nil {
						return nil, nil, err
					}
					if err := whole.Merge(file); err != nil {
						return nil, nil, err
					}
				}
				intent := &engine.Intent{Said: whole, Properties: []tree.Setting{}}
				for _, one := range c.Properties {
					intent.Properties = append(intent.Properties, tree.Setting{Name: one[0], Kind: one[1], Value: one[2]})
				}
				recorded := intent.Record()
				// what is recorded is read back as what it was
				again, err := engine.ReadIntent(&tree.RecordedIntent{Rows: recorded.Rows})
				if err != nil {
					return nil, nil, err
				}
				if !sameIntent(again, intent) {
					t.Errorf("read back as %+v, %+v", again.Said, again.Properties)
				}
				return intent, recorded, nil
			}
			intent, recorded, err := came()
			result := "ok"
			if err != nil {
				result = orbital.CodeOf(err)
			}
			if result != c.Expect.Result {
				t.Fatalf("got %s (%v), want %s", result, err, c.Expect.Result)
			}
			if err != nil {
				return
			}
			value, _ := json.Marshal(intent.Said.Value())
			want, _ := json.Marshal(evaluatedFrom(t, c.Expect.Value))
			if !bytes.Equal(value, want) {
				t.Errorf("value:\n%s\nwant:\n%s", value, want)
			}
			if pkl := intent.Said.Pkl(intent.Properties); c.Expect.Pkl == nil || pkl != *c.Expect.Pkl {
				t.Errorf("wrote:\n%s\nwant:\n%v", pkl, c.Expect.Pkl)
			}
			rows := [][4]string{}
			for _, row := range recorded.Rows {
				rows = append(rows, [4]string{row.Kind, row.Name, row.Written, row.Value})
			}
			if !slices.Equal(rows, c.Expect.Rows) {
				t.Errorf("rows:\n%q\nwant:\n%q", rows, c.Expect.Rows)
			}
		})
}
