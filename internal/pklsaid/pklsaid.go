// Package pklsaid is what is known of how Pkl says things, and needs no Pkl
// to know: the patterns it allows modules by, and what an error of its says
// and where. The package schema, which evaluates Pkl, is built only with
// Pkl's library: this is apart from it so that it is built and tested
// without.
package pklsaid

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Beside returns the modules a file may import that may import no file but
// itself, as the patterns Pkl allows modules by: Pkl's own, and what is in
// the directory it is in, which is one that was made for it and has nothing
// else.
func Beside(path string) []string {
	dir := filepath.Dir(path)
	// the directory as it is named, and as it is found: on a Mac the two are
	// not the same for a temporary one
	dirs := []string{dir}
	if found, err := filepath.EvalSymlinks(dir); err == nil && found != dir {
		dirs = append(dirs, found)
	}
	allowed := []string{"pkl:"}
	for _, dir := range dirs {
		// A pattern is a regular expression. Whatever is not a letter, a
		// digit or a / is any one character, or what a URI writes in the
		// place of one: Pkl and whoever names the file to it do not write
		// the same ones so.
		var pattern strings.Builder
		pattern.WriteString("file://")
		for _, c := range filepath.ToSlash(dir) + "/" {
			if c == '/' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				pattern.WriteRune(c)
			} else {
				pattern.WriteString("(?:.|(?:%[0-9A-Fa-f]{2})+)")
			}
		}
		allowed = append(allowed, pattern.String())
	}
	return allowed
}

var (
	// excerpt is a line of a file as Pkl shows it where an error is, with
	// its number before it, and frame is the line beneath, which says which
	// file that is: and its line too, where Pkl is run as a command.
	excerpt = regexp.MustCompile(`^\s*([0-9]+) \| `)
	frame   = regexp.MustCompile(`^at .*\((.*?)(?:, line ([0-9]+))?\)$`)
	// colour is what a terminal is told to change how text looks.
	colour = regexp.MustCompile("\x1b\\[[0-9;]*m")
)

// Said returns what Pkl's error, output, says of a file that was written
// here, at path, from another: the message, and the line of what it was
// written from where the evaluator says a line of the file and lines has
// one for it, as "message (line 12)". lines is, for each line of the file,
// the line of what it was written from, or 0.
//
// What Pkl says is its message, and then each place the error passed
// through, innermost first: a line of the file as it is written, with its
// number before it, "12 | text", and beneath it which file that is, "at name
// (file:///the/file.pkl)". Pkl that is run as a command says the line there
// too, "(file:///the/file.pkl, line 12)", and Pkl that is in the program
// does not: so the line is the one that is said there, or else the number
// before the line that is shown.
//
// The message is said as it is, but for a line of it that names the file.
// Of the places, the first that is in the file and is from a line of what
// it was written from is the one, and nothing else of them is said: a line
// of the file itself is no line of anyone's.
func Said(output, path string, lines []int) string {
	// with no colour in it, were any put there
	output = colour.ReplaceAllString(output, "")
	text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(output), "–– Pkl Error ––"))
	var message []string
	// shown is the number before the line that is shown for the place that
	// is being read, or 0
	from, placed, shown := 0, false, 0
	named := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
	for _, line := range strings.Split(text, "\n") {
		// places that are the same many times over are said once, in a box
		boxed := strings.HasPrefix(line, "┌") || strings.HasPrefix(line, "│") || strings.HasPrefix(line, "└")
		line = strings.TrimRight(strings.TrimLeft(line, "┌│└─ "), "\r")
		if boxed || excerpt.MatchString(line) || strings.HasPrefix(line, "at ") {
			placed = true
		}
		// and nothing that names the file is said, wherever it is
		if !placed && !strings.Contains(line, named) {
			message = append(message, line)
		}
		if numbered := excerpt.FindStringSubmatch(line); numbered != nil && shown == 0 {
			shown, _ = strconv.Atoi(numbered[1])
		}
		found := frame.FindStringSubmatch(line)
		if found == nil {
			continue
		}
		at := shown
		shown = 0
		if found[2] != "" {
			at, _ = strconv.Atoi(found[2])
		}
		if from == 0 && at >= 1 && at <= len(lines) && isFile(found[1], path) {
			from = lines[at-1]
		}
	}
	what := strings.TrimSpace(strings.Join(message, "\n"))
	if from > 0 {
		return fmt.Sprintf("%s (line %d)", what, from)
	}
	return what
}

// isFile reports whether the URI that Pkl names a module by is the file at
// path, as it is named or as it is found.
func isFile(uri, path string) bool {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" {
		return false
	}
	if parsed.Path == filepath.ToSlash(path) {
		return true
	}
	a, errA := filepath.EvalSymlinks(filepath.FromSlash(parsed.Path))
	b, errB := filepath.EvalSymlinks(path)
	return errA == nil && errB == nil && a == b
}
