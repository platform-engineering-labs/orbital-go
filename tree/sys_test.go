package tree_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// What a machine is said to be: what a container is held to, read from the
// files of Linux's cgroups, and the settings of sys that come of it.
//
// The vectors are shared with the Rust implementation, which generates them.

type sysCase struct {
	Name string `json:"name"`
	// Kind is what is asked.
	//
	//   - limits: the machine has Cores and Memory, and the files are Files,
	//     each by its whole path. What is expected is the settings of sys
	//     that are of processors and memory, each name:type=value.
	//   - listed: how many processors the list Text is, or none.
	//   - meminfo: the bytes of memory /proc/meminfo with Text says, or none.
	//   - fqdn: the name with its domain of a machine whose name is Text,
	//     with what Files has of /etc/hosts and /etc/resolv.conf, and after
	//     it the settings of sys that are of its name, each name:type=value.
	Kind   string            `json:"kind"`
	Files  map[string]string `json:"files"`
	Cores  uint64            `json:"cores"`
	Memory uint64            `json:"memory"`
	Text   string            `json:"text"`
	Expect []string          `json:"expect"`
}

func TestSysVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/sys.json", 28,
		func(c sysCase) string { return c.Name },
		func(t *testing.T, c sysCase) {
			orNone := func(found uint64, is bool) []string {
				if !is {
					return []string{"none"}
				}
				return []string{strconv.FormatUint(found, 10)}
			}
			var got []string
			switch c.Kind {
			case "listed":
				got = orNone(tree.CoresListed(c.Text))
			case "meminfo":
				got = orNone(tree.MeminfoTotal(c.Text))
			case "fqdn":
				whole := tree.FQDN(c.Text, c.Files["/etc/hosts"], c.Files["/etc/resolv.conf"])
				got = []string{whole}
				facts := tree.Facts{Cores: 1, Memory: 1, Hostname: c.Text, FQDN: whole}
				for _, one := range facts.Settings() {
					if slices.Contains([]string{"domain", "fqdn", "hostname"}, one.Name) {
						got = append(got, one.Name+":"+one.Kind+"="+one.Value)
					}
				}
			case "limits":
				read := func(path string) (string, bool) {
					said, has := c.Files[path]
					return strings.TrimSpace(said), has
				}
				facts := tree.Facts{Cores: c.Cores, Memory: c.Memory, Limits: tree.LimitsOf(read)}
				for _, one := range facts.Settings() {
					if strings.HasPrefix(one.Name, "cores") || strings.HasPrefix(one.Name, "memory") {
						got = append(got, one.Name+":"+one.Kind+"="+one.Value)
					}
				}
			default:
				t.Fatalf("unknown kind %q", c.Kind)
			}
			if !slices.Equal(got, c.Expect) {
				t.Errorf("got %q, want %q", got, c.Expect)
			}
		})
}

// What this machine is is found, with nothing that fails: it has a processor
// at least, and is the system this was built for.
func TestWhatThisMachineIsIsFound(t *testing.T) {
	facts := tree.GatherFacts()
	if facts.Cores < 1 || facts.CoresUsable() < 1 || facts.CoresUsable() > facts.Cores {
		t.Errorf("processors: %d, and %d that can be used", facts.Cores, facts.CoresUsable())
	}
	if facts.Memory == 0 || facts.MemoryUsable() == 0 || facts.MemoryUsable() > facts.Memory {
		t.Errorf("memory: %d, and %d that can be used", facts.Memory, facts.MemoryUsable())
	}
	if (facts.OS != "linux" && facts.OS != "darwin") || (facts.Arch != "arm64" && facts.Arch != "x8664") {
		t.Errorf("the system is %s on %s", facts.OS, facts.Arch)
	}
	if facts.OSVersion == "" {
		t.Error("the system has no version")
	}
	if facts.Hostname != "" && !strings.HasPrefix(facts.FQDN, facts.Hostname) {
		t.Errorf("%s is not the name %s with its domain", facts.FQDN, facts.Hostname)
	}
	var names []string
	for _, one := range facts.Settings() {
		names = append(names, one.Name)
	}
	if !slices.IsSorted(names) {
		t.Errorf("the settings are not in the order of their names: %q", names)
	}
	for _, name := range []string{"arch", "cores", "cores_usable", "fqdn", "hostname", "memory", "memory_usable", "os", "os_version"} {
		if !slices.Contains(names, name) {
			t.Errorf("%s is not among %q", name, names)
		}
	}
}
