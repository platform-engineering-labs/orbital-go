package orbital_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
)

// What is to be done about an error is said by its code, and is the same in
// the Rust library: both are held to testdata/vectors/hints.json.
func TestEachCodeThatHasAHintHasTheOneThatIsWritten(t *testing.T) {
	text, err := os.ReadFile("testdata/vectors/hints.json")
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Hints map[string]string `json:"hints"`
	}
	if err := json.Unmarshal(text, &written); err != nil {
		t.Fatal(err)
	}
	if len(written.Hints) < 7 {
		t.Fatalf("%d hints", len(written.Hints))
	}
	for code, hint := range written.Hints {
		if got := orbital.HintOf(orbital.Code(code)); got != hint {
			t.Errorf("%s: %q, and %q is written", code, got, hint)
		}
		// a clause, as a message is: no capital, and no full stop
		if strings.ToLower(hint[:1]) != hint[:1] || strings.HasSuffix(hint, ".") {
			t.Errorf("%s: %q", code, hint)
		}
	}
	// and a code that is not written has none
	for _, code := range []orbital.Code{orbital.CodeInvalidName, orbital.CodeNoSuchPackage, orbital.CodeIO, "none-such"} {
		if got := orbital.HintOf(code); got != "" {
			t.Errorf("%s: %q", code, got)
		}
	}
	// an error says what went wrong, and its hint what to do
	frozen := &orbital.Error{Code: orbital.CodeFrozen, Message: "a.example/app is frozen"}
	if frozen.Error() != "a.example/app is frozen" || frozen.Hint() != "thaw it before changing it" {
		t.Errorf("%q %q", frozen.Error(), frozen.Hint())
	}
}
