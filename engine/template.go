package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Templates: text with Pkl in it, from which a file is written when a tree
// is configured.
//
// A template is a file that is named .otpl, as in
// share/app/server.conf.otpl: that is how they are named, and nothing here
// holds one to it.
//
//	<%= expression %>   a Pkl expression, whose value is written
//	<% code %>          a piece of a Pkl object body: for (x in xs) {, when (c) {, } else {, }, local x = …
//	<%# words %>        a comment, which writes nothing
//	<%% and %%>         a <% and a %> that are text
//
// Everything else is text, and is written as it is.
//
//   - A line that holds only tags that write nothing leaves no line: the
//     blanks before them and between them are not written, nor is the end of
//     the line. A tag that writes nothing is one of code or a comment, and a
//     blank is a space or a tab.
//   - <%- takes the blanks before it, and -%> the blanks after it and the
//     end of the line, where a line is to be joined to the next for another
//     reason.
//   - A tag ends at the first %> that has no % before it, and a %%> in one
//     is a %> there.
//   - The end of a line is a line feed, or a carriage return and a line
//     feed.
//
// A template is made into a Pkl module, which is evaluated: its text is an
// element of a listing, an expression is an element that is interpolated,
// and code is put in as it is, since what Pkl generates with is a member of
// an object body already. What makes the module is text for text, and
// evaluates nothing: this package has no Pkl in it. A [TemplateRenderer]
// evaluates the module, and the package template gives one.

// pieceKind is which kind of piece of a template a piece is.
type pieceKind int

const (
	pieceText pieceKind = iota
	pieceExpr
	pieceCode
	pieceComment
)

// piece is a piece of a template, with the line of the template it begins
// on, and for a tag whether it takes the blanks before it and what is after
// it.
type piece struct {
	line        int
	kind        pieceKind
	text        string
	left, right bool
}

// quiet reports whether it is a tag that writes nothing.
func (p piece) quiet() bool { return p.kind == pieceCode || p.kind == pieceComment }

func allBlank(text string) bool { return strings.Trim(text, " \t") == "" }

// piecesOf returns the pieces of a template, in order.
//
// It fails with [orbital.CodeInvalidTemplate] for a tag that is not closed,
// with its line.
func piecesOf(source string) ([]piece, error) {
	var out []piece
	rest := source
	line := 1
	text, textLine := "", 1
	flush := func() {
		if text != "" {
			out = append(out, piece{line: textLine, kind: pieceText, text: text})
			text = ""
		}
	}
	for {
		at := strings.Index(rest, "<%")
		if at < 0 {
			if text == "" {
				textLine = line
			}
			text += rest
			break
		}
		before, after := rest[:at], rest[at+2:]
		if text == "" {
			textLine = line
		}
		text += before
		line += strings.Count(before, "\n")
		if literal, is := strings.CutPrefix(after, "%"); is {
			// kept as it is written, and made a <% when the text is done
			text += "<%%"
			rest = literal
			continue
		}
		// the first %> with no % before it
		end, from := -1, 0
		for end < 0 {
			found := strings.Index(after[from:], "%>")
			if found < 0 {
				return nil, errorf(orbital.CodeInvalidTemplate, "invalid template: line %d: a `<%%` that is not closed", line)
			}
			found += from
			if found > 0 && after[found-1] == '%' {
				from = found + 2
				continue
			}
			end = found
		}
		flush()
		body := after[:end]
		tagLine := line
		line += strings.Count(body, "\n")
		rest = after[end+2:]
		left := strings.HasPrefix(body, "-")
		if left {
			body = body[1:]
		}
		right := strings.HasSuffix(body, "-") && len(body) > 1
		if right {
			body = body[:len(body)-1]
		}
		said := func(body string) string { return strings.ReplaceAll(body, "%%>", "%>") }
		// what is in a tag begins on the line it is first written on, which
		// is not the tag's where lines are left before it
		inside := strings.TrimPrefix(body, "=")
		leading := len(inside) - len(strings.TrimLeftFunc(inside, unicode.IsSpace))
		one := piece{line: tagLine + strings.Count(inside[:leading], "\n"), left: left, right: right}
		switch {
		case strings.HasPrefix(body, "#"):
			one.kind = pieceComment
		case strings.HasPrefix(body, "="):
			one.kind, one.text = pieceExpr, said(strings.TrimSpace(body[1:]))
		default:
			one.kind, one.text = pieceCode, said(strings.TrimSpace(body))
		}
		out = append(out, one)
	}
	flush()

	// A line that holds only tags that write nothing leaves no line. The
	// line a tag is on is looked at from the tag outward: before it, back to
	// the start of the line, and after it, on to its end.
	alone := make([]bool, len(out))
	for at := range out {
		if !out[at].quiet() {
			continue
		}
		// the start of the template is the start of a line, and its end the
		// end of one
		before, after := true, true
	back:
		for index := at - 1; index >= 0; index-- {
			one := out[index]
			switch one.kind {
			case pieceText:
				// back to the start of the line: and the line is blank so far
				if newline := strings.LastIndex(one.text, "\n"); newline >= 0 {
					before = allBlank(one.text[newline+1:])
					break back
				}
				if !allBlank(one.text) {
					before = false
					break back
				}
			case pieceExpr:
				before = false
				break back
			}
			// one that began on a line before is where this line begins
		}
	on:
		for index := at + 1; index < len(out); index++ {
			one := out[index]
			switch one.kind {
			case pieceText:
				if newline := strings.Index(one.text, "\n"); newline >= 0 {
					// a line may end with a carriage return before its end
					after = allBlank(strings.TrimSuffix(one.text[:newline], "\r"))
					break on
				}
				if !allBlank(one.text) {
					after = false
					break on
				}
			case pieceExpr:
				after = false
				break on
			case pieceCode:
				if strings.Contains(one.text, "\n") {
					break on
				}
			}
		}
		alone[at] = before && after
	}
	for at := range out {
		takesBefore, takesAfter := alone[at] || out[at].left, alone[at] || out[at].right
		if takesBefore && at > 0 && out[at-1].kind == pieceText {
			out[at-1].text = strings.TrimRight(out[at-1].text, " \t")
		}
		if takesAfter && at+1 < len(out) && out[at+1].kind == pieceText {
			next := &out[at+1]
			next.text = strings.TrimLeft(next.text, " \t")
			afterLine, is := strings.CutPrefix(next.text, "\r\n")
			if !is {
				afterLine, is = strings.CutPrefix(next.text, "\n")
			}
			if is {
				next.line++
				next.text = afterLine
			}
		}
	}
	// and what is text for a tag is the tag
	for at := range out {
		if out[at].kind == pieceText {
			out[at].text = strings.ReplaceAll(strings.ReplaceAll(out[at].text, "<%%", "<%"), "%%>", "%>")
		}
	}
	return slices.DeleteFunc(out, func(one piece) bool { return one.kind == pieceText && one.text == "" }), nil
}

// CompiledTemplate is a template as a Pkl module, and for each line of the
// module the line of the template it is from: 0, for one that is from none.
type CompiledTemplate struct {
	Module string
	Lines  []int
}

// CompileTemplate makes the template source a Pkl module. roots is what a
// template reads, as Pkl that says each by its name: see [TemplateRoots].
// The module evaluates to text, what the template writes.
//
// It fails with [orbital.CodeInvalidTemplate] for a tag that is not closed.
func CompileTemplate(source, roots string) (*CompiledTemplate, error) {
	pieces, err := piecesOf(source)
	if err != nil {
		return nil, err
	}
	compiled := &CompiledTemplate{}
	var module strings.Builder
	add := func(line int, text string) {
		compiled.Lines = append(compiled.Lines, line)
		module.WriteString(text + "\n")
	}
	for _, line := range linesOf(roots) {
		add(0, line)
	}
	add(0, "local __parts: Listing<String> = new {")
	for _, one := range pieces {
		switch one.kind {
		case pieceText:
			add(one.line, "  "+quotedPkl(one.text))
		case pieceExpr:
			// whatever it is, as interpolation writes it: and on one line,
			// since a string that is written on one does not go on
			oneLine := linesOf(one.text)
			for at := range oneLine {
				oneLine[at] = strings.TrimSpace(oneLine[at])
			}
			add(one.line, `  "\(`+strings.Join(oneLine, " ")+`)"`)
		case pieceCode:
			for at, part := range linesOf(one.text) {
				add(one.line+at, "  "+strings.TrimRightFunc(part, unicode.IsSpace))
			}
		}
	}
	add(0, "}")
	add(0, `text = __parts.join("")`)
	compiled.Module = module.String()
	return compiled, nil
}

// linesOf returns the lines of text: each without what ends it, and none
// for the end of the last.
func linesOf(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for at := range lines {
		lines[at] = strings.TrimSuffix(lines[at], "\r")
	}
	return lines
}

// TemplateRenderer evaluates the Pkl module a template was made. Package
// template gives one, which evaluates with Pkl: nothing here does.
type TemplateRenderer interface {
	// Render evaluates compiled, and returns the text it comes to. named is
	// what the template is called where it cannot be evaluated: its path and
	// its package, say.
	//
	// The module reads nothing: not the environment, and no file. It fails
	// with [orbital.CodePkl] where it cannot be evaluated, as "the template
	// named cannot be evaluated: …", with the line of the template where
	// the evaluator knows it: compiled.Lines says, for each line of the
	// module, the line of the template it is from.
	Render(compiled *CompiledTemplate, named string) (string, error)
}

// RenderTemplate evaluates the template source with what it reads, roots:
// what it writes. named is what the template is called where it cannot be
// evaluated: its path, say.
//
// It fails with [orbital.CodeInvalidTemplate] for a tag that is not closed,
// with [orbital.CodeInvalidRequest] where no renderer was given, and as
// [TemplateRenderer.Render] does.
func RenderTemplate(renderer TemplateRenderer, source, roots, named string) (string, error) {
	compiled, err := CompileTemplate(source, roots)
	if err != nil {
		if failed, is := err.(*orbital.Error); is && failed.Code == orbital.CodeInvalidTemplate {
			return "", errorf(orbital.CodeInvalidTemplate, "invalid template: %s: %s", named, strings.TrimPrefix(failed.Message, "invalid template: "))
		}
		return "", err
	}
	if renderer == nil {
		return "", noRenderer()
	}
	return renderer.Render(compiled, named)
}

// noRenderer is the error for evaluating a template with nothing that
// evaluates one.
func noRenderer() error {
	return errorf(orbital.CodeInvalidRequest,
		"invalid request: a template is to be evaluated, and the tree was opened with nothing that evaluates one: the package template gives one")
}

// TemplateOf is the package a template is of.
type TemplateOf struct {
	Name      string
	Publisher string
	// Version is the release it is, 1.4.0, without when it was built.
	Version string
}

// TemplateIn is the tree a template is written in.
type TemplateIn struct {
	Root string
	OS   string
	Arch string
	// Properties is what the properties of the tree's Treefiles came to.
	Properties []tree.Setting
}

// readable is a value as a template reads it. What has names is an object
// whose members are read by their names, upstream.url, and what is a list is
// a listing: the rest is as Pkl writes it.
func readable(value any) string {
	inside := func(what string, inner []string) string {
		if len(inner) == 0 {
			return "new " + what + " {}"
		}
		return "new " + what + " { " + strings.Join(inner, "; ") + " }"
	}
	switch value := value.(type) {
	case []any:
		var inner []string
		for _, one := range value {
			inner = append(inner, readable(one))
		}
		return inside("Listing", inner)
	case map[string]any:
		var inner []string
		for _, name := range slices.Sorted(maps.Keys(value)) {
			inner = append(inner, member(name)+" = "+readable(value[name]))
		}
		return inside("Dynamic", inner)
	}
	return writtenPkl(value)
}

// TemplateSizes are the settings of sys that are a size of memory, and are
// read as one.
var TemplateSizes = []string{"memory", "memory_limit", "memory_usable"}

// TemplateSometimes are the settings of sys that are there only where there
// is one: a template reads the others as null, and does not fail for them.
var TemplateSometimes = []string{"cores_limit", "domain", "memory_limit"}

// TemplateRoots returns what a template reads, as the Pkl that says it: cfg,
// pkg, tree and sys.
//
//   - cfg is what the tree was told, by namespace: told is each setting with
//     its namespace, in the order of the namespaces and then the names.
//   - pkg is the package the template is of.
//   - tree is the tree, with what the properties of its Treefiles came to as
//     tree.properties.
//   - sys is what the machine is. Its memory is a size, 16.gib say, and what
//     it has only sometimes is null where it has not.
//
// A name that is not there is an error when it is read: each is an object
// that has what it has and no more. A setting that is a mapping is one too,
// so that what is in it is read by its name.
func TemplateRoots(told []tree.NamedSetting, of TemplateOf, within TemplateIn, machine []tree.Setting) string {
	var out strings.Builder
	literal := func(setting tree.Setting) string { return readable(settingValue(setting)) }
	out.WriteString("local cfg = new Dynamic {\n")
	namespace, any := "", false
	for _, one := range told {
		if !any || namespace != one.Namespace {
			if any {
				out.WriteString("  }\n")
			}
			out.WriteString("  " + member(one.Namespace) + " = new Dynamic {\n")
			namespace, any = one.Namespace, true
		}
		out.WriteString("    " + member(one.Name) + " = " + literal(one.Setting) + "\n")
	}
	if any {
		out.WriteString("  }\n")
	}
	out.WriteString("}\n")
	fmt.Fprintf(&out, "local pkg = new Dynamic {\n  name = %s\n  publisher = %s\n  version = %s\n}\n",
		quotedPkl(of.Name), quotedPkl(of.Publisher), quotedPkl(of.Version))
	fmt.Fprintf(&out, "local tree = new Dynamic {\n  root = %s\n  os = %s\n  arch = %s\n  properties = new Dynamic {\n",
		quotedPkl(within.Root), quotedPkl(within.OS), quotedPkl(within.Arch))
	for _, property := range within.Properties {
		out.WriteString("    " + member(property.Name) + " = " + literal(property) + "\n")
	}
	out.WriteString("  }\n}\n")
	out.WriteString("local sys = new Dynamic {\n")
	for _, name := range TemplateSometimes {
		if !slices.ContainsFunc(machine, func(setting tree.Setting) bool { return setting.Name == name }) {
			out.WriteString("  " + name + " = null\n")
		}
	}
	for _, setting := range machine {
		value := literal(setting)
		if slices.Contains(TemplateSizes, setting.Name) {
			value = setting.Value + ".b"
		}
		out.WriteString("  " + member(setting.Name) + " = " + value + "\n")
	}
	out.WriteString("}\n")
	return out.String()
}
