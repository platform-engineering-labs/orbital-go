package engine_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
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
	return a.Said.Equal(b.Said) && slices.Equal(a.Properties, b.Properties) && slices.EqualFunc(a.Layers, b.Layers, tree.IntentLayer.Equal)
}

func TestIntentVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/intents.json", 30,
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

// A number a Treefile tells a tree is an integer only where it is written as
// one, and a number in a value that is JSON is written as the Rust
// implementation writes it: the fewest digits that say it, with a fraction,
// or an exponent where it is very large or very small.
func TestANumberATreefileTellsIsOfTheKindItIsWrittenAs(t *testing.T) {
	file, err := engine.TreefileOf(evaluatedFrom(t, []byte(`{"config": {"app": {
		"int": 8443, "negative": -7, "most": 18446744073709551615, "more": 18446744073709551616,
		"whole": 2.0, "powered": 1e3, "large": 1e21, "small": 0.000001, "zero": 0.0, "less": -0,
		"listed": [1, 1.50, 1e3, -0, 1e15, 1e16, 123456789012345680000, 0.00001, 0.000001, 1.5e-7, "a <b>\u0001\n"]
	}}}`)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"int:Int=8443",
		"large:Float=1000000000000000000000.0",
		"less:Float=-0.0",
		`listed:other=[1,1.5,1000.0,-0.0,1000000000000000.0,1e16,1.2345678901234568e20,0.00001,1e-6,1.5e-7,"a` + " " + `<b>\u0001\n"]`,
		"more:Float=18446744073709552000.0",
		"most:Int=18446744073709551615",
		"negative:Int=-7",
		"powered:Float=1000.0",
		"small:Float=0.000001",
		"whole:Float=2.0",
		"zero:Float=0.0",
	}
	got := []string{}
	for _, one := range file.Told["app"] {
		got = append(got, one.Name+":"+one.Kind+"="+one.Value)
	}
	if !slices.Equal(got, want) {
		t.Errorf("told\n%q\nwant\n%q", got, want)
	}
	// and it is written as what evaluates to it again
	const written = "    large = 1000000000000000000000.0\n    less = -0.0\n" +
		"    listed = new Listing { 1; 1.5; 1000.0; -0.0; 1000000000000000.0; 10000000000000000.0; 123456789012345680000.0; 0.00001; 0.000001; 0.00000015; "
	if pkl := file.Pkl(nil); !strings.Contains(pkl, written) {
		t.Errorf("wrote:\n%s", pkl)
	}
	// but for an integer over what one of 64 bits with a sign holds, which
	// the Rust implementation reads back as text
	file.Told["app"] = slices.DeleteFunc(file.Told["app"], func(one tree.Setting) bool { return one.Name == "most" })
	again, err := engine.TreefileOf(file.Value())
	if err != nil || !again.Equal(file) {
		t.Errorf("read back as %+v: %v", again, err)
	}
}
