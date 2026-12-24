package orbital

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Version is a semantic version and, for a build, the time it was built:
// 1.2.3, 1.2.3-rc.1, 1.2.3_20261221T093000Z.
//
// Semantic versioning's build metadata, +build.42, is not accepted: the build
// time says which build a version is. Use [ParseVersion] to make one from
// text.
type Version struct {
	Major, Minor, Patch uint64
	// PreRelease is the pre-release identifiers, joined by dots. Empty for none.
	PreRelease string
	// BuildTime is when this build was made. It is zero for a version that
	// stands for a release.
	BuildTime BuildTime
}

func isNumeric(identifier string) bool {
	for i := 0; i < len(identifier); i++ {
		if identifier[i] < '0' || identifier[i] > '9' {
			return false
		}
	}
	return true
}

// ParseVersion parses a version: a semantic version, optionally followed by
// '_' and a build time.
func ParseVersion(text string) (Version, error) {
	bad := func(why string) (Version, error) {
		return Version{}, errorf(CodeInvalidVersion, "invalid version %q: %s", text, why)
	}

	var version Version
	semver, buildTime, hasTime := strings.Cut(text, "_")
	if hasTime {
		parsed, ok := parseBuildTime(buildTime)
		if !ok {
			return bad("the build time must be a valid UTC time in the form YYYYMMDDTHHMMSSZ")
		}
		version.BuildTime = parsed
	}
	if strings.Contains(semver, "+") {
		return bad("build metadata is not supported: a build is identified by its build time")
	}
	core, pre, hasPre := strings.Cut(semver, "-")
	// an empty pre-release after its hyphen is not "none"
	if hasPre && pre == "" {
		return bad("the pre-release after '-' must not be empty")
	}

	numbers := strings.Split(core, ".")
	if len(numbers) != 3 {
		return bad("must be major.minor.patch")
	}
	for i, target := range []*uint64{&version.Major, &version.Minor, &version.Patch} {
		part := numbers[i]
		if part == "" || !isNumeric(part) {
			return bad("major, minor and patch must be digits")
		}
		if len(part) > 1 && part[0] == '0' {
			return bad("major, minor and patch must not have leading zeros")
		}
		number, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return bad("major, minor and patch must each fit in 64 bits")
		}
		*target = number
	}

	identifiers := func(list string) bool {
		for _, identifier := range strings.Split(list, ".") {
			if identifier == "" {
				return false
			}
			for i := 0; i < len(identifier); i++ {
				c := identifier[i]
				if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && c != '-' {
					return false
				}
			}
			if isNumeric(identifier) && len(identifier) > 1 && identifier[0] == '0' {
				return false
			}
		}
		return true
	}
	if pre != "" && !identifiers(pre) {
		return bad("pre-release identifiers must be non-empty, contain only letters, digits and '-', and have no leading zero if numeric")
	}
	version.PreRelease = pre
	return version, nil
}

// Semver returns the semantic version alone, without the build time:
// 1.2.3-rc.1.
func (v Version) Semver() string {
	out := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.PreRelease != "" {
		out += "-" + v.PreRelease
	}
	return out
}

// String returns the text form, with the build time when there is one.
func (v Version) String() string {
	if v.BuildTime.IsZero() {
		return v.Semver()
	}
	return v.Semver() + "_" + v.BuildTime.String()
}

func compareUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// comparePre compares two pre-releases. None is after any.
func comparePre(a, b string) int {
	switch {
	case a == "" && b == "":
		return 0
	case a == "":
		return 1
	case b == "":
		return -1
	}
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(left) && i < len(right); i++ {
		x, y := left[i], right[i]
		var order int
		switch xn, yn := isNumeric(x), isNumeric(y); {
		case xn && yn:
			// both are digits without leading zeros: the longer is the larger
			if order = compareUint(uint64(len(x)), uint64(len(y))); order == 0 {
				order = strings.Compare(x, y)
			}
		case xn:
			order = -1
		case yn:
			order = 1
		default:
			order = strings.Compare(x, y)
		}
		if order != 0 {
			return order
		}
	}
	return compareUint(uint64(len(left)), uint64(len(right)))
}

// CompareRelease compares the releases of two versions: major, minor, patch
// and pre-release, without regard to build time. It returns -1, 0 or 1.
func (v Version) CompareRelease(other Version) int {
	if c := compareUint(v.Major, other.Major); c != 0 {
		return c
	}
	if c := compareUint(v.Minor, other.Minor); c != 0 {
		return c
	}
	if c := compareUint(v.Patch, other.Patch); c != 0 {
		return c
	}
	return comparePre(v.PreRelease, other.PreRelease)
}

// Compare orders versions: by release, then build time. It returns -1, 0 or 1.
func (v Version) Compare(other Version) int {
	if c := v.CompareRelease(other); c != 0 {
		return c
	}
	return v.BuildTime.Compare(other.BuildTime)
}

// Release returns the release this is a build of: the same, without the
// build time.
func (v Version) Release() Version {
	v.BuildTime = BuildTime{}
	return v
}

// IsBuild reports whether this says which build it is: it has a build time.
func (v Version) IsBuild() bool { return !v.BuildTime.IsZero() }

// SameRelease reports whether two versions are the same release.
func (v Version) SameRelease(other Version) bool { return v.CompareRelease(other) == 0 }

// SameBuild reports whether two versions are the same build: the same
// release, built at the same time. Two versions without a build time are not
// builds at all.
func (v Version) SameBuild(other Version) bool {
	return v.SameRelease(other) && !v.BuildTime.IsZero() && v.BuildTime == other.BuildTime
}

// BuildTime is when a build was made, in UTC to the second: 20261221T093000Z.
//
// The zero value is no build time. It is not a valid time: there is no month
// zero.
type BuildTime struct {
	year                             uint16
	month, day, hour, minute, second uint8
}

// NewBuildTime returns a build time from its parts. It reports false if they
// are not a real date and time: the year at most 9999, the hour below 24, the
// minute and second below 60.
func NewBuildTime(year, month, day, hour, minute, second int) (BuildTime, bool) {
	if year < 0 || year > 9999 || month < 1 || month > 12 {
		return BuildTime{}, false
	}
	leap := year%4 == 0 && (year%100 != 0 || year%400 == 0)
	days := 31
	switch month {
	case 4, 6, 9, 11:
		days = 30
	case 2:
		days = 28
		if leap {
			days = 29
		}
	}
	if day < 1 || day > days || hour < 0 || hour > 23 || minute < 0 || minute > 59 || second < 0 || second > 59 {
		return BuildTime{}, false
	}
	return BuildTime{uint16(year), uint8(month), uint8(day), uint8(hour), uint8(minute), uint8(second)}, true
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// BuildTimeFromUnix returns the build time for a count of seconds since
// 1970-01-01T00:00:00Z. It reports false outside the years 0 to 9999.
func BuildTimeFromUnix(seconds int64) (BuildTime, bool) {
	days := floorDiv(seconds, 86_400)
	inDay := seconds - days*86_400

	// days since 0000-03-01, then the civil date; after Howard Hinnant's
	// "chrono-Compatible Low-Level Date Algorithms"
	shifted := days + 719_468
	era := floorDiv(shifted, 146_097)
	dayOfEra := shifted - era*146_097
	yearOfEra := (dayOfEra - dayOfEra/1_460 + dayOfEra/36_524 - dayOfEra/146_096) / 365
	dayOfYear := dayOfEra - (365*yearOfEra + yearOfEra/4 - yearOfEra/100)
	shiftedMonth := (5*dayOfYear + 2) / 153
	day := dayOfYear - (153*shiftedMonth+2)/5 + 1
	month := shiftedMonth + 3
	if shiftedMonth >= 10 {
		month = shiftedMonth - 9
	}
	year := yearOfEra + era*400
	if month <= 2 {
		year++
	}
	if year < 0 || year > 9999 {
		return BuildTime{}, false
	}
	return NewBuildTime(int(year), int(month), int(day), int(inDay/3_600), int(inDay%3_600/60), int(inDay%60))
}

// Year returns the year, from 0 to 9999.
func (t BuildTime) Year() int { return int(t.year) }

// Month returns the month, from 1.
func (t BuildTime) Month() int { return int(t.month) }

// Day returns the day of the month, from 1.
func (t BuildTime) Day() int { return int(t.day) }

// Hour returns the hour.
func (t BuildTime) Hour() int { return int(t.hour) }

// Minute returns the minute.
func (t BuildTime) Minute() int { return int(t.minute) }

// Second returns the second.
func (t BuildTime) Second() int { return int(t.second) }

// Time returns the build time as a moment, in UTC.
func (t BuildTime) Time() time.Time {
	return time.Date(t.Year(), time.Month(t.month), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

// Unix returns the count of seconds since 1970-01-01T00:00:00Z.
func (t BuildTime) Unix() int64 { return t.Time().Unix() }

// BuildTimeOf returns the build time for a moment, dropping any fraction of a
// second. It reports false outside the years 0 to 9999.
func BuildTimeOf(t time.Time) (BuildTime, bool) { return BuildTimeFromUnix(t.Unix()) }

// ParseBuildTime parses YYYYMMDDTHHMMSSZ.
func ParseBuildTime(text string) (BuildTime, error) {
	parsed, ok := parseBuildTime(text)
	if !ok {
		return BuildTime{}, errorf(CodeInvalidVersion, "invalid version %q: the build time must be a valid UTC time in the form YYYYMMDDTHHMMSSZ", text)
	}
	return parsed, nil
}

func parseBuildTime(text string) (BuildTime, bool) {
	if len(text) != 16 || text[8] != 'T' || text[15] != 'Z' {
		return BuildTime{}, false
	}
	number := func(from, to int) int {
		n := 0
		for i := from; i < to; i++ {
			if text[i] < '0' || text[i] > '9' {
				return -1
			}
			n = n*10 + int(text[i]-'0')
		}
		return n
	}
	// a part that is not digits is -1, which NewBuildTime refuses
	return NewBuildTime(number(0, 4), number(4, 6), number(6, 8), number(9, 11), number(11, 13), number(13, 15))
}

// IsZero reports whether this is no build time.
func (t BuildTime) IsZero() bool { return t == BuildTime{} }

// Compare orders build times. No build time is before any.
func (t BuildTime) Compare(other BuildTime) int {
	a := [6]int{int(t.year), int(t.month), int(t.day), int(t.hour), int(t.minute), int(t.second)}
	b := [6]int{int(other.year), int(other.month), int(other.day), int(other.hour), int(other.minute), int(other.second)}
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// String returns YYYYMMDDTHHMMSSZ, or "" for no build time.
func (t BuildTime) String() string {
	if t.IsZero() {
		return ""
	}
	return fmt.Sprintf("%04d%02d%02dT%02d%02d%02dZ", t.year, t.month, t.day, t.hour, t.minute, t.second)
}
