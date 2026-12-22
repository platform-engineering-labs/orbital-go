package orbital_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.
// Both must give the same outcome for every case.

// parsed is the result of reading something: "ok" and the text it is written
// back as, or an error code.
type parsed struct {
	Result string  `json:"result"`
	Text   *string `json:"text"`
}

func (p parsed) String() string {
	if p.Text == nil {
		return p.Result
	}
	return fmt.Sprintf("%s %q", p.Result, *p.Text)
}

// outcome is what a parse gave: its text form, or its error's code.
func outcome(value fmt.Stringer, err error) parsed {
	if err != nil {
		return parsed{Result: orbital.CodeOf(err)}
	}
	text := value.String()
	return parsed{Result: "ok", Text: &text}
}

func check(t *testing.T, got, want parsed, err error) {
	t.Helper()
	if got.String() != want.String() {
		t.Errorf("got %s, want %s (error: %v)", got, want, err)
	}
}

type text string

func (s text) String() string { return string(s) }

type kindCase struct {
	Name   string  `json:"name"`
	Kind   string  `json:"kind"`
	Text   string  `json:"text"`
	Host   *string `json:"host"`
	Expect parsed  `json:"expect"`
}

func kindName(c kindCase) string { return c.Name }

func TestNameVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/names.json", 45, kindName, func(t *testing.T, c kindCase) {
		var value fmt.Stringer
		var err error
		switch c.Kind {
		case "name":
			value, err = orbital.ParseName(c.Text)
		case "package":
			value, err = orbital.ParsePackageName(c.Text)
		case "reference":
			value, err = orbital.ParseReference(c.Text)
		case "id":
			value, err = orbital.ParseID(c.Text)
		default:
			t.Fatalf("unknown kind %q", c.Kind)
		}
		check(t, outcome(value, err), c.Expect, err)
	})
}

func TestVersionVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/versions.json", 55, kindName, func(t *testing.T, c kindCase) {
		version, err := orbital.ParseVersion(c.Text)
		check(t, outcome(version, err), c.Expect, err)
	})
}

type orderCase struct {
	Name   string `json:"name"`
	A      string `json:"a"`
	B      string `json:"b"`
	Expect struct {
		Release   string `json:"release"`
		Order     string `json:"order"`
		SameBuild bool   `json:"same_build"`
	} `json:"expect"`
}

func sign(order int) string {
	switch {
	case order < 0:
		return "<"
	case order > 0:
		return ">"
	}
	return "="
}

func TestVersionOrderVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/version_order.json", 20,
		func(c orderCase) string { return c.Name },
		func(t *testing.T, c orderCase) {
			a, err := orbital.ParseVersion(c.A)
			if err != nil {
				t.Fatal(err)
			}
			b, err := orbital.ParseVersion(c.B)
			if err != nil {
				t.Fatal(err)
			}
			if got := sign(a.CompareRelease(b)); got != c.Expect.Release {
				t.Errorf("release: got %s, want %s", got, c.Expect.Release)
			}
			if got := sign(a.Compare(b)); got != c.Expect.Order {
				t.Errorf("order: got %s, want %s", got, c.Expect.Order)
			}
			if got := a.SameBuild(b); got != c.Expect.SameBuild {
				t.Errorf("same build: got %v, want %v", got, c.Expect.SameBuild)
			}
			// the order is the same seen from the other side
			if a.Compare(b) != -b.Compare(a) || a.CompareRelease(b) != -b.CompareRelease(a) || a.SameBuild(b) != b.SameBuild(a) {
				t.Error("not the same from the other side")
			}
			if (a == b) != (a.Compare(b) == 0) {
				t.Error("equal and ordered equal disagree")
			}
		})
}

type buildTimeCase struct {
	Name    string `json:"name"`
	Seconds int64  `json:"seconds"`
	Expect  parsed `json:"expect"`
}

func TestBuildTimeVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/build_times.json", 15,
		func(c buildTimeCase) string { return c.Name },
		func(t *testing.T, c buildTimeCase) {
			buildTime, ok := orbital.BuildTimeFromUnix(c.Seconds)
			if !ok {
				check(t, parsed{Result: "out-of-range"}, c.Expect, nil)
				return
			}
			check(t, outcome(buildTime, nil), c.Expect, nil)
			// what is written reads back as the same time
			if again, err := orbital.ParseBuildTime(buildTime.String()); err != nil || again != buildTime {
				t.Errorf("read back as %v, %v", again, err)
			}
			// the standard library agrees
			if got, _ := orbital.BuildTimeOf(time.Unix(c.Seconds, 999).UTC()); got != buildTime {
				t.Errorf("BuildTimeOf gives %v", got)
			}
			if want := time.Unix(c.Seconds, 0).UTC().Format("20060102T150405Z"); buildTime.String() != want {
				t.Errorf("the time package says %s", want)
			}
		})
}

func TestPlatformVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/platforms.json", 40, kindName, func(t *testing.T, c kindCase) {
		var value fmt.Stringer
		var err error
		switch c.Kind {
		case "os":
			value, err = orbital.ParseOS(c.Text)
		case "arch":
			value, err = orbital.ParseArch(c.Text)
		case "platform":
			value, err = orbital.ParsePlatform(c.Text)
		case "runs":
			var pkg, host orbital.Platform
			if pkg, err = orbital.ParsePlatform(c.Text); err != nil {
				break
			}
			if host, err = orbital.ParsePlatform(*c.Host); err != nil {
				break
			}
			accepted := false
			for _, platform := range host.Accepts() {
				accepted = accepted || platform == pkg
			}
			// what a host accepts is exactly what runs on it
			if !host.IsHost() || accepted != pkg.RunsOn(host) {
				t.Errorf("accepts and runs on disagree")
			}
			value = text("no")
			if pkg.RunsOn(host) {
				value = text("yes")
			}
		case "accepts":
			var host orbital.Platform
			if host, err = orbital.ParsePlatform(c.Text); err != nil {
				break
			}
			var names []string
			for _, platform := range host.Accepts() {
				names = append(names, platform.String())
			}
			value = text(strings.Join(names, " "))
		default:
			t.Fatalf("unknown kind %q", c.Kind)
		}
		check(t, outcome(value, err), c.Expect, err)
	})
}

type requirementCase struct {
	Name        string `json:"name"`
	Requirement string `json:"requirement"`
	Version     string `json:"version"`
	Expect      string `json:"expect"`
}

func TestRequirementVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/requirements.json", 50,
		func(c requirementCase) string { return c.Name },
		func(t *testing.T, c requirementCase) {
			version, err := orbital.ParseVersion(c.Version)
			if err != nil {
				t.Fatal(err)
			}
			requirement, err := orbital.ParseRequirement([]byte(c.Requirement))
			got := orbital.CodeOf(err)
			if err == nil {
				got = "unmet"
				if requirement.IsMetBy(version) {
					got = "met"
				}
				// what is written reads back as the same requirement
				written, err := requirement.JSON()
				if err != nil {
					t.Fatal(err)
				}
				if again, err := orbital.ParseRequirement(written); err != nil || again.Compare(requirement) != 0 {
					t.Errorf("read back as %+v, %v", again, err)
				}
			}
			if got != c.Expect {
				t.Errorf("got %q, want %q (error: %v)", got, c.Expect, err)
			}
		})
}

type requestCase struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Expect struct {
		Result    string  `json:"result"`
		Text      *string `json:"text"`
		Publisher *string `json:"publisher"`
		Operator  *string `json:"operator"`
	} `json:"expect"`
}

func TestRequestVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/requests.json", 12,
		func(c requestCase) string { return c.Name },
		func(t *testing.T, c requestCase) {
			request, err := orbital.ParseRequest(c.Text)
			if got := outcome(request, err); got.Result != c.Expect.Result {
				t.Fatalf("got %q, want %q (error: %v)", got.Result, c.Expect.Result, err)
			}
			if err != nil {
				return
			}
			if request.String() != *c.Expect.Text {
				t.Errorf("written as %q, want %q", request, *c.Expect.Text)
			}
			if string(request.Operator()) != *c.Expect.Operator {
				t.Errorf("operator %s, want %s", request.Operator(), *c.Expect.Operator)
			}
			name, hasPublisher := request.Reference.PackageName()
			switch {
			case hasPublisher != (c.Expect.Publisher != nil):
				t.Errorf("publisher: got %v, want %v", hasPublisher, c.Expect.Publisher != nil)
			case hasPublisher && name.Publisher.String() != *c.Expect.Publisher:
				t.Errorf("publisher %s, want %s", name.Publisher, *c.Expect.Publisher)
			}
		})
}

func TestFieldVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/fields.json", 65, kindName, func(t *testing.T, c kindCase) {
		var value fmt.Stringer
		var err error
		switch c.Kind {
		case "path":
			value, err = orbital.ParseTreePath(c.Text)
		case "target":
			value, err = orbital.ParseTarget(c.Text)
		case "owner":
			value, err = orbital.ParseOwner(c.Text)
		case "mode":
			value, err = orbital.ParseMode(c.Text)
		default:
			t.Fatalf("unknown kind %q", c.Kind)
		}
		check(t, outcome(value, err), c.Expect, err)
	})
}

type manifestCase struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	JSON   string `json:"json"`
	Expect parsed `json:"expect"`
}

// rewrite reads text as a header or a manifest and writes it back.
func rewrite(kind string, data []byte) ([]byte, error) {
	if kind == "header" {
		header, err := orbital.ParseHeader(data)
		if err != nil {
			return nil, err
		}
		return header.JSON()
	}
	manifest, err := orbital.ParseManifest(data)
	if err != nil {
		return nil, err
	}
	return manifest.JSON(), nil
}

func TestManifestVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/manifests.json", 180,
		func(c manifestCase) string { return c.Name },
		func(t *testing.T, c manifestCase) {
			if c.Kind != "header" && c.Kind != "manifest" {
				t.Fatalf("unknown kind %q", c.Kind)
			}
			written, err := rewrite(c.Kind, []byte(c.JSON))
			check(t, outcome(text(written), err), c.Expect, err)
			if err != nil {
				return
			}
			// what is written is read back as itself
			if again, err := rewrite(c.Kind, written); err != nil || string(again) != string(written) {
				t.Errorf("read back as %s, %v", again, err)
			}
		})
}

type signatureCase struct {
	Name             string           `json:"name"`
	Kind             string           `json:"kind"`
	JSON             string           `json:"json"`
	Signatures       []string         `json:"signatures"`
	Trust            opki.DomainTrust `json:"trust"`
	Now              time.Time        `json:"now"`
	MaxClockSkewSecs int64            `json:"max_clock_skew_seconds"`
	Expect           struct {
		Result   string   `json:"result"`
		Failures []string `json:"failures"`
	} `json:"expect"`
}

func (c *signatureCase) run() error {
	policy := opki.VerifyPolicy{Now: c.Now, MaxClockSkew: time.Duration(c.MaxClockSkewSecs) * time.Second}
	if c.Kind == "manifest" {
		manifest, err := orbital.ParseManifest([]byte(c.JSON))
		if err != nil {
			return err
		}
		_, err = manifest.Verify(&c.Trust, policy)
		return err
	}
	header, err := orbital.ParseHeader([]byte(c.JSON))
	if err != nil {
		return err
	}
	var signatures []*orbital.Signature
	for _, text := range c.Signatures {
		signature, err := orbital.ParseSignature([]byte(text))
		if err != nil {
			return err
		}
		signatures = append(signatures, signature)
	}
	_, err = header.Verify(signatures, &c.Trust, policy)
	return err
}

func TestSignatureVectors(t *testing.T) {
	vectortest.Run(t, "testdata/vectors/signatures.json", 25,
		func(c signatureCase) string { return c.Name },
		func(t *testing.T, c signatureCase) {
			if c.Kind != "header" && c.Kind != "manifest" {
				t.Fatalf("unknown kind %q", c.Kind)
			}
			err := c.run()
			got := "ok"
			if err != nil {
				got = orbital.CodeOf(err)
			}
			if got != c.Expect.Result {
				t.Fatalf("got %q, want %q (error: %v)", got, c.Expect.Result, err)
			}
			var failures []string
			if failed, ok := err.(*orbital.Error); ok {
				for _, failure := range failed.Failures {
					failures = append(failures, orbital.CodeOf(failure))
				}
			}
			gotJSON, _ := json.Marshal(failures)
			wantJSON, _ := json.Marshal(c.Expect.Failures)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("failures: got %s, want %s", gotJSON, wantJSON)
			}
		})
}
