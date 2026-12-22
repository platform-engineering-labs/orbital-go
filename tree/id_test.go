package tree_test

import (
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.
// The text each case expects was worked out from the layout alone.

type idOutcome struct {
	Result string  `json:"result"`
	Text   *string `json:"text"`
	Millis *int64  `json:"millis"`
	Random *string `json:"random"`
}

func (o idOutcome) String() string {
	if o.Text == nil {
		return o.Result
	}
	return fmt.Sprintf("%s %s %d %s", o.Result, *o.Text, *o.Millis, *o.Random)
}

type idCase struct {
	Name   string    `json:"name"`
	Kind   string    `json:"kind"`
	Millis *int64    `json:"millis"`
	Random *string   `json:"random"`
	Text   *string   `json:"text"`
	Expect idOutcome `json:"expect"`
}

func TestTransactionIDVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/transaction_ids.json", 24,
		func(c idCase) string { return c.Name },
		func(t *testing.T, c idCase) {
			var id tree.TransactionID
			var err error
			switch c.Kind {
			case "make":
				bytes, _ := hex.DecodeString(*c.Random)
				id, err = tree.NewTransactionID(*c.Millis, [15]byte(bytes))
			case "parse":
				id, err = tree.ParseTransactionID(*c.Text)
			default:
				t.Fatalf("unknown kind %s", c.Kind)
			}
			got := idOutcome{Result: orbital.CodeOf(err)}
			if err == nil {
				text, millis, random := id.String(), id.Millis(), id.Random()
				encoded := hex.EncodeToString(random[:])
				got = idOutcome{Result: "ok", Text: &text, Millis: &millis, Random: &encoded}
			}
			if got.String() != c.Expect.String() {
				t.Errorf("got %s, want %s (%v)", got, c.Expect, err)
			}
		})
}

func TestIDsSortInTheOrderOfTheirTimes(t *testing.T) {
	then := int64(1_797_897_600_000)
	earlier, _ := tree.NewTransactionID(then, [15]byte{255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255})
	later, _ := tree.NewTransactionID(then+4, [15]byte{})
	if !(earlier.String() < later.String()) {
		t.Errorf("%s is not before %s", earlier, later)
	}
	// one that is made now is of now
	made := tree.NewTransactionIDNow()
	if away := time.Since(made.Time()); away < -5*time.Second || away > 5*time.Second {
		t.Errorf("made at %v", made.Time())
	}
	if made.Random() == tree.NewTransactionIDNow().Random() {
		t.Error("two ids with the same random bytes")
	}
	if again, err := tree.ParseTransactionID(made.String()); err != nil || again != made {
		t.Errorf("read back: %v %v", again, err)
	}
}
