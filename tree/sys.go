package tree

import (
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// What the machine is: the namespace sys of what a tree was told.
//
// It is found, and not kept: a machine is not what it was when a tree was
// made on it, and a tree is not always on the machine it was made on. So sys
// is read and never set, and is found again each time it is asked for.
//
//	cores                the machine's logical processors
//	memory               the machine's memory, in bytes
//	cores_limit          the processors a container is held to, which may be a part of one
//	memory_limit         the memory a container is held to, in bytes
//	cores_usable         the lesser of cores and cores_limit, whole, and at least 1
//	memory_usable        the lesser of memory and memory_limit
//	hostname             the machine's name
//	fqdn                 the machine's name with its domain, where the machine says one
//	domain               that domain: what follows the first . of fqdn
//	os, os_version, arch the system that is running
//
// The two limits are there only where there is one, and so is domain.

// SysNamespace is the namespace of what the machine is.
const SysNamespace = "sys"

// Limits is what a container is held to, where it is held to anything.
type Limits struct {
	// Cores is processors, which may be a part of one, if HasCores.
	Cores    float64
	HasCores bool
	// Memory is memory, in bytes, if HasMemory.
	Memory    uint64
	HasMemory bool
}

// noMemoryLimit is what a memory limit at or over is none: what the first
// version of cgroups says where nothing is set is near the most a number can
// be.
const noMemoryLimit = 1 << 62

// whole reads text as a whole number that is not under 0, as it is written
// in tens.
func whole(text string) (uint64, bool) {
	// a sign that says nothing is taken, and no other
	if rest, signed := strings.CutPrefix(text, "+"); signed && rest != "" && rest[0] >= '0' && rest[0] <= '9' {
		text = rest
	}
	number, err := strconv.ParseUint(text, 10, 64)
	return number, err == nil
}

// LimitsOf returns what the process is held to by Linux's cgroups, of either
// version, read from the files they are: read gives what is in the file at a
// whole path, and whether there is one.
//
//   - The cgroup the process is in is what /proc/self/cgroup says, and it is
//     held to the least of what that cgroup and each one above it is held
//     to.
//   - Version 2 is where /sys/fs/cgroup/cgroup.controllers is: the cgroup is
//     the line 0::<path>, memory is memory.max, and processors are cpu.max,
//     a quota and a period. max is no limit.
//   - Version 1 is otherwise: memory is memory.limit_in_bytes under
//     /sys/fs/cgroup/memory, in the cgroup the line with memory names, and
//     processors are cpu.cfs_quota_us over cpu.cfs_period_us under
//     /sys/fs/cgroup/cpu, or /sys/fs/cgroup/cpu,cpuacct, in the cgroup the
//     line with cpu names. A quota that is not over 0 is no limit.
//
// What cannot be read, or is not a number, is no limit.
func LimitsOf(read func(path string) (string, bool)) Limits {
	membership, has := read("/proc/self/cgroup")
	if !has {
		return Limits{}
	}
	// each line is id:controllers:path
	var lines [][]string
	for line := range strings.SplitSeq(membership, "\n") {
		if parts := strings.SplitN(strings.TrimSuffix(line, "\r"), ":", 3); len(parts) == 3 {
			lines = append(lines, parts)
		}
	}
	// the cgroup at a path and each one above it, down to the root
	above := func(path string) []string {
		var at []string
		for part := range strings.SplitSeq(path, "/") {
			if part != "" {
				at = append(at, part)
			}
		}
		var all []string
		for {
			var one strings.Builder
			for _, part := range at {
				one.WriteString("/" + part)
			}
			all = append(all, one.String())
			if len(at) == 0 {
				return all
			}
			at = at[:len(at)-1]
		}
	}
	number := func(path string) (int64, bool) {
		text, has := read(path)
		if !has {
			return 0, false
		}
		parsed, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		return parsed, err == nil
	}
	var limits Limits
	memory := func(path string) {
		bytes, has := number(path)
		if !has || bytes < 0 || uint64(bytes) >= noMemoryLimit {
			return
		}
		if !limits.HasMemory || uint64(bytes) < limits.Memory {
			limits.Memory, limits.HasMemory = uint64(bytes), true
		}
	}
	// a period that is not said is what it is where none is set
	cores := func(quota int64, hasQuota bool, period int64, hasPeriod bool) {
		if !hasPeriod {
			period = 100_000
		}
		if !hasQuota || quota <= 0 || period <= 0 {
			return
		}
		if one := float64(quota) / float64(period); !limits.HasCores || one < limits.Cores {
			limits.Cores, limits.HasCores = one, true
		}
	}

	if _, second := read("/sys/fs/cgroup/cgroup.controllers"); second {
		path := "/"
		for _, line := range lines {
			if line[0] == "0" && line[1] == "" {
				path = line[2]
				break
			}
		}
		for _, cgroup := range above(path) {
			base := "/sys/fs/cgroup" + cgroup
			memory(base + "/memory.max")
			if said, has := read(base + "/cpu.max"); has {
				parts := strings.Fields(said)
				var quota, period int64
				var errQuota, errPeriod error = strconv.ErrSyntax, strconv.ErrSyntax
				if len(parts) > 0 {
					quota, errQuota = strconv.ParseInt(parts[0], 10, 64)
				}
				if len(parts) > 1 {
					period, errPeriod = strconv.ParseInt(parts[1], 10, 64)
				}
				cores(quota, errQuota == nil, period, errPeriod == nil)
			}
		}
		return limits
	}

	of := func(controller string) string {
		for _, line := range lines {
			if slices.Contains(strings.Split(line[1], ","), controller) {
				return line[2]
			}
		}
		return "/"
	}
	for _, cgroup := range above(of("memory")) {
		memory("/sys/fs/cgroup/memory" + cgroup + "/memory.limit_in_bytes")
	}
	// the two controllers are kept together, under one name or the other
	base := "/sys/fs/cgroup/cpu,cpuacct"
	if _, has := read("/sys/fs/cgroup/cpu/cpu.cfs_period_us"); has {
		base = "/sys/fs/cgroup/cpu"
	}
	for _, cgroup := range above(of("cpu")) {
		quota, hasQuota := number(base + cgroup + "/cpu.cfs_quota_us")
		period, hasPeriod := number(base + cgroup + "/cpu.cfs_period_us")
		cores(quota, hasQuota, period, hasPeriod)
	}
	return limits
}

// Facts is what the machine is.
type Facts struct {
	// Cores is the machine's logical processors.
	Cores uint64
	// Memory is the machine's memory, in bytes.
	Memory uint64
	Limits Limits
	// Hostname is the machine's name.
	Hostname string
	// FQDN is the machine's name with its domain: see [FQDN].
	FQDN string
	// OS is the system that is running: linux or darwin.
	OS string
	// OSVersion is its version: the kernel's release on Linux, and the
	// version of macOS on a Mac.
	OSVersion string
	// Arch is arm64 or x8664.
	Arch string
}

// decimal returns a number that may be no integer as a setting has one: in
// full, and with its fraction.
func decimal(number float64) string {
	written := strconv.FormatFloat(number, 'f', -1, 64)
	if strings.Contains(written, ".") {
		return written
	}
	return written + ".0"
}

// CoresUsable returns the processors that can be used: the lesser of the
// machine's and what a container is held to, whole, and at least 1.
func (f Facts) CoresUsable() uint64 {
	if f.Limits.HasCores && f.Limits.Cores < float64(f.Cores) {
		return max(uint64(math.Floor(f.Limits.Cores)), 1)
	}
	return max(f.Cores, 1)
}

// Domain returns the machine's domain, and whether it has one: what follows
// the first . of its name with its domain.
func (f Facts) Domain() (string, bool) {
	_, domain, _ := strings.Cut(f.FQDN, ".")
	return domain, domain != ""
}

// MemoryUsable returns the memory that can be used: the lesser of the
// machine's and what a container is held to.
func (f Facts) MemoryUsable() uint64 {
	if f.Limits.HasMemory {
		return min(f.Limits.Memory, f.Memory)
	}
	return f.Memory
}

// Settings returns the facts as the settings of the namespace sys, in the
// order of their names.
func (f Facts) Settings() []Setting {
	count := func(number uint64) string { return strconv.FormatUint(number, 10) }
	all := []Setting{
		{Name: "arch", Kind: "String", Value: f.Arch},
		{Name: "cores", Kind: "Int", Value: count(f.Cores)},
		{Name: "cores_usable", Kind: "Int", Value: count(f.CoresUsable())},
		{Name: "fqdn", Kind: "String", Value: f.FQDN},
		{Name: "hostname", Kind: "String", Value: f.Hostname},
		{Name: "memory", Kind: "Int", Value: count(f.Memory)},
		{Name: "memory_usable", Kind: "Int", Value: count(f.MemoryUsable())},
		{Name: "os", Kind: "String", Value: f.OS},
		{Name: "os_version", Kind: "String", Value: f.OSVersion},
	}
	if domain, has := f.Domain(); has {
		all = append(all, Setting{Name: "domain", Kind: "String", Value: domain})
	}
	if f.Limits.HasCores {
		all = append(all, Setting{Name: "cores_limit", Kind: "Float", Value: decimal(f.Limits.Cores)})
	}
	if f.Limits.HasMemory {
		all = append(all, Setting{Name: "memory_limit", Kind: "Int", Value: count(f.Limits.Memory)})
	}
	slices.SortFunc(all, func(a, b Setting) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// GatherFacts finds what this machine is. What cannot be found is 0, or
// nothing: nothing here fails.
func GatherFacts() Facts {
	file := func(path string) (string, bool) {
		text, err := os.ReadFile(path)
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(string(text)), true
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x8664"
	}
	cores, memory, version := machine(file)
	if cores == 0 {
		// what the program will run at once is the least that is so
		cores = uint64(max(runtime.NumCPU(), 0))
	}
	// the machine's name, or nothing where it has none that can be read
	hostname, _ := os.Hostname()
	hostname = strings.ToValidUTF8(hostname, "\uFFFD")
	// a file that cannot be read says nothing
	hosts, _ := file("/etc/hosts")
	resolv, _ := file("/etc/resolv.conf")
	return Facts{
		Cores:     cores,
		Memory:    memory,
		Limits:    LimitsOf(file),
		Hostname:  hostname,
		FQDN:      FQDN(hostname, hosts, resolv),
		OS:        runtime.GOOS,
		OSVersion: version,
		Arch:      arch,
	}
}

// lowered returns text with its letters of ASCII made small, and nothing
// else changed.
func lowered(text string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'A' && c <= 'Z' {
			return c + ('a' - 'A')
		}
		return c
	}, text)
}

// FQDN returns a machine's name with its domain, from what the machine
// itself says: its name, its /etc/hosts and its /etc/resolv.conf, each ""
// where there is none. Nothing is looked up, so it is the same with no
// network, and is not always what a lookup of the name would give.
//
//  1. A name with a . in it has its domain already, and is it.
//  2. Otherwise, where a line of hosts has the name among its names, the
//     first name on that line that is the name and then a . and more.
//  3. Otherwise, where resolv says a domain, the name, a . and it: the
//     domain is what follows domain, or the first of what follows search,
//     on whichever such line is last.
//  4. Otherwise the name alone.
//
// Names are compared without regard to case. What follows a # on a line is
// not read, and a . at the end of a domain is left off.
func FQDN(hostname, hosts, resolv string) string {
	if hostname == "" || strings.Contains(hostname, ".") {
		return hostname
	}
	// the words of a line, but for what follows a #
	said := func(line string) []string {
		line, _, _ = strings.Cut(line, "#")
		return strings.Fields(line)
	}
	qualified := lowered(hostname) + "."
	for line := range strings.SplitSeq(hosts, "\n") {
		words := said(line)
		if len(words) < 2 {
			continue
		}
		// the first is the address, and is no name
		names := words[1:]
		if !slices.ContainsFunc(names, func(name string) bool { return lowered(name) == lowered(hostname) }) {
			continue
		}
		for _, name := range names {
			if len(name) > len(qualified) && strings.HasPrefix(lowered(name), qualified) {
				return strings.TrimRight(name, ".")
			}
		}
	}
	domain := ""
	for line := range strings.SplitSeq(resolv, "\n") {
		words := said(line)
		if len(words) == 0 || (words[0] != "domain" && words[0] != "search") {
			continue
		}
		// one that says nothing leaves none
		domain = ""
		if len(words) > 1 {
			domain = strings.TrimRight(words[1], ".")
		}
	}
	if domain == "" {
		return hostname
	}
	return hostname + "." + domain
}

// CoresListed returns how many processors a list of them is, and whether it is a
// list of any: 0-3,8-11 is eight.
func CoresListed(list string) (uint64, bool) {
	var count uint64
	for one := range strings.SplitSeq(strings.TrimSpace(list), ",") {
		if one == "" {
			continue
		}
		first, last, isRange := strings.Cut(one, "-")
		if !isRange {
			last = first
		}
		from, isFrom := whole(first)
		to, isTo := whole(last)
		if !isFrom || !isTo || to < from {
			return 0, false
		}
		count += to - from + 1
	}
	return count, count > 0
}

// MeminfoTotal returns the machine's memory, of what /proc/meminfo has, and
// whether it says.
func MeminfoTotal(meminfo string) (uint64, bool) {
	for line := range strings.SplitSeq(meminfo, "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			return 0, false
		}
		kibibytes, is := whole(parts[1])
		if !is || kibibytes > math.MaxUint64/1024 {
			return 0, false
		}
		return kibibytes * 1024, true
	}
	return 0, false
}
