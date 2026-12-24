package orbital

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// JSON, read strictly and written one way.
//
// Headers and manifests are signed as JSON, so both ends must agree on every
// byte. This is a small reader and writer that do exactly what the design
// says and nothing else: the same code as the Rust implementation, in Go.
// encoding/json would not do: it matches field names without regard to case,
// keeps the last of a repeated field, and repairs what is not UTF-8.

// maxDepth is how many levels of values there may be, the outermost being the
// first. A manifest needs five.
const maxDepth = 16

type jsonKind int

const (
	jsonNull jsonKind = iota
	jsonBool
	jsonNumber
	jsonString
	jsonArray
	jsonObject
)

// jsonValue is a JSON value as it was written.
type jsonValue struct {
	kind jsonKind
	// text is a string's contents, or a number's text. A number is only
	// interpreted by whoever reads the field.
	text  string
	items []jsonValue
	// fields are in the order they were written. No name appears twice.
	fields []jsonField
}

type jsonField struct {
	name  string
	value jsonValue
}

func (k jsonKind) String() string {
	switch k {
	case jsonNull:
		return "null"
	case jsonBool:
		return "a boolean"
	case jsonNumber:
		return "a number"
	case jsonString:
		return "a string"
	case jsonArray:
		return "an array"
	default:
		return "an object"
	}
}

func badJSON(format string, args ...any) *Error {
	return errorf(CodeInvalidJSON, "invalid JSON: "+format, args...)
}

// parseJSON parses one JSON value, with nothing after it but whitespace.
func parseJSON(text []byte) (jsonValue, error) {
	if !utf8.Valid(text) {
		return jsonValue{}, badJSON("the text is not valid UTF-8")
	}
	p := &jsonParser{text: text}
	p.whitespace()
	value, err := p.value(0)
	if err != nil {
		return jsonValue{}, err
	}
	p.whitespace()
	if p.at != len(p.text) {
		return jsonValue{}, badJSON("unexpected text at byte %d", p.at)
	}
	return value, nil
}

type jsonParser struct {
	// text is valid UTF-8.
	text []byte
	at   int
}

// peek returns the next byte, or -1 at the end.
func (p *jsonParser) peek() int {
	if p.at < len(p.text) {
		return int(p.text[p.at])
	}
	return -1
}

func (p *jsonParser) whitespace() {
	for {
		switch p.peek() {
		case ' ', '\t', '\n', '\r':
			p.at++
		default:
			return
		}
	}
}

func (p *jsonParser) fail(what string) error {
	return badJSON("%s at byte %d", what, p.at)
}

func (p *jsonParser) literal(word string, value jsonValue) (jsonValue, error) {
	if strings.HasPrefix(string(p.text[p.at:]), word) {
		p.at += len(word)
		return value, nil
	}
	return jsonValue{}, p.fail("unexpected text")
}

func isDigit(c int) bool { return c >= '0' && c <= '9' }

func (p *jsonParser) value(depth int) (jsonValue, error) {
	if depth >= maxDepth {
		return jsonValue{}, p.fail("nested too deeply")
	}
	switch c := p.peek(); {
	case c == '{':
		return p.object(depth)
	case c == '[':
		return p.array(depth)
	case c == '"':
		text, err := p.string()
		return jsonValue{kind: jsonString, text: text}, err
	case c == 't':
		return p.literal("true", jsonValue{kind: jsonBool})
	case c == 'f':
		return p.literal("false", jsonValue{kind: jsonBool})
	case c == 'n':
		return p.literal("null", jsonValue{kind: jsonNull})
	case c == '-' || isDigit(c):
		return p.number()
	case c == -1:
		return jsonValue{}, p.fail("unexpected end of input")
	default:
		return jsonValue{}, p.fail("unexpected text")
	}
}

func (p *jsonParser) object(depth int) (jsonValue, error) {
	p.at++ // {
	object := jsonValue{kind: jsonObject}
	p.whitespace()
	if p.peek() == '}' {
		p.at++
		return object, nil
	}
	for {
		p.whitespace()
		if p.peek() != '"' {
			return jsonValue{}, p.fail("expected a field name")
		}
		name, err := p.string()
		if err != nil {
			return jsonValue{}, err
		}
		for _, seen := range object.fields {
			if seen.name == name {
				return jsonValue{}, badJSON("duplicate field %q", name)
			}
		}
		p.whitespace()
		if p.peek() != ':' {
			return jsonValue{}, p.fail("expected ':'")
		}
		p.at++
		p.whitespace()
		value, err := p.value(depth + 1)
		if err != nil {
			return jsonValue{}, err
		}
		object.fields = append(object.fields, jsonField{name, value})
		p.whitespace()
		switch p.peek() {
		case ',':
			p.at++
		case '}':
			p.at++
			return object, nil
		default:
			return jsonValue{}, p.fail("expected ',' or '}'")
		}
	}
}

func (p *jsonParser) array(depth int) (jsonValue, error) {
	p.at++ // [
	array := jsonValue{kind: jsonArray}
	p.whitespace()
	if p.peek() == ']' {
		p.at++
		return array, nil
	}
	for {
		p.whitespace()
		item, err := p.value(depth + 1)
		if err != nil {
			return jsonValue{}, err
		}
		array.items = append(array.items, item)
		p.whitespace()
		switch p.peek() {
		case ',':
			p.at++
		case ']':
			p.at++
			return array, nil
		default:
			return jsonValue{}, p.fail("expected ',' or ']'")
		}
	}
}

func (p *jsonParser) digits() {
	for isDigit(p.peek()) {
		p.at++
	}
}

func (p *jsonParser) number() (jsonValue, error) {
	start := p.at
	if p.peek() == '-' {
		p.at++
	}
	switch c := p.peek(); {
	case c == '0':
		p.at++
	case isDigit(c):
		p.digits()
	default:
		return jsonValue{}, p.fail("expected a digit")
	}
	if p.peek() == '.' {
		p.at++
		if !isDigit(p.peek()) {
			return jsonValue{}, p.fail("expected a digit")
		}
		p.digits()
	}
	if c := p.peek(); c == 'e' || c == 'E' {
		p.at++
		if c := p.peek(); c == '+' || c == '-' {
			p.at++
		}
		if !isDigit(p.peek()) {
			return jsonValue{}, p.fail("expected a digit")
		}
		p.digits()
	}
	return jsonValue{kind: jsonNumber, text: string(p.text[start:p.at])}, nil
}

func (p *jsonParser) string() (string, error) {
	p.at++ // "
	var out []byte
	for {
		c := p.peek()
		if c == -1 {
			return "", p.fail("unexpected end of input in a string")
		}
		p.at++
		switch {
		case c == '"':
			// whole characters were copied from valid UTF-8, and escapes encoded as UTF-8
			return string(out), nil
		case c == '\\':
			escape := p.peek()
			if escape == -1 {
				return "", p.fail("unexpected end of input in a string")
			}
			p.at++
			var r rune
			switch escape {
			case '"':
				r = '"'
			case '\\':
				r = '\\'
			case '/':
				r = '/'
			case 'b':
				r = '\b'
			case 'f':
				r = '\f'
			case 'n':
				r = '\n'
			case 'r':
				r = '\r'
			case 't':
				r = '\t'
			case 'u':
				var err error
				if r, err = p.unicodeEscape(); err != nil {
					return "", err
				}
			default:
				return "", p.fail("unknown escape sequence")
			}
			out = utf8.AppendRune(out, r)
		case c < 0x20:
			return "", p.fail("unescaped control character in a string")
		default:
			out = append(out, byte(c))
		}
	}
}

// unicodeEscape returns the character of a \uXXXX escape, or of a pair of
// them that make a surrogate pair. The \u has been read.
func (p *jsonParser) unicodeEscape() (rune, error) {
	first, err := p.hex4()
	if err != nil {
		return 0, err
	}
	switch {
	case first >= 0xD800 && first <= 0xDBFF:
		if !strings.HasPrefix(string(p.text[p.at:]), `\u`) {
			return 0, p.fail("unpaired surrogate in a \\u escape")
		}
		p.at += 2
		second, err := p.hex4()
		if err != nil {
			return 0, err
		}
		if second < 0xDC00 || second > 0xDFFF {
			return 0, p.fail("unpaired surrogate in a \\u escape")
		}
		return 0x10000 + (first-0xD800)<<10 + (second - 0xDC00), nil
	case first >= 0xDC00 && first <= 0xDFFF:
		return 0, p.fail("unpaired surrogate in a \\u escape")
	default:
		return first, nil
	}
}

func (p *jsonParser) hex4() (rune, error) {
	var code rune
	for range 4 {
		var digit rune
		switch c := p.peek(); {
		case isDigit(c):
			digit = rune(c - '0')
		case c >= 'a' && c <= 'f':
			digit = rune(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			digit = rune(c - 'A' + 10)
		default:
			return 0, p.fail("expected four hex digits")
		}
		p.at++
		code = code<<4 | digit
	}
	return code, nil
}

// jsonFields are the fields of an object, read one by one by name. Reading
// every field and then calling finish rejects any that nobody asked for.
type jsonFields struct {
	// what the object is, for messages.
	what   string
	fields []jsonField
	taken  []bool
}

func newJSONFields(value jsonValue, what string) (*jsonFields, error) {
	if value.kind != jsonObject {
		return nil, badJSON("%s must be an object, found %s", what, value.kind)
	}
	return &jsonFields{what: what, fields: value.fields, taken: make([]bool, len(value.fields))}, nil
}

// take returns a field's value, if the field is there.
func (f *jsonFields) take(name string) (jsonValue, bool) {
	for i, field := range f.fields {
		if field.name == name && !f.taken[i] {
			f.taken[i] = true
			return field.value, true
		}
	}
	return jsonValue{}, false
}

func (f *jsonFields) required(name string) (jsonValue, error) {
	value, ok := f.take(name)
	if !ok {
		return jsonValue{}, badJSON("%s is missing the field %q", f.what, name)
	}
	return value, nil
}

func (f *jsonFields) asString(name string, value jsonValue) (string, error) {
	if value.kind != jsonString {
		return "", badJSON("the field %q of %s must be a string, found %s", name, f.what, value.kind)
	}
	return value.text, nil
}

func (f *jsonFields) string(name string) (string, error) {
	value, err := f.required(name)
	if err != nil {
		return "", err
	}
	return f.asString(name, value)
}

// optionalString returns a field's string and whether the field is there.
func (f *jsonFields) optionalString(name string) (string, bool, error) {
	value, ok := f.take(name)
	if !ok {
		return "", false, nil
	}
	text, err := f.asString(name, value)
	return text, err == nil, err
}

// uint64 reads a whole number, written as digits only.
func (f *jsonFields) uint64(name string) (uint64, error) {
	value, err := f.required(name)
	if err != nil {
		return 0, err
	}
	wrong := func(found string) error {
		return badJSON("the field %q of %s must be an unsigned 64-bit integer, found %s", name, f.what, found)
	}
	if value.kind != jsonNumber {
		return 0, wrong(value.kind.String())
	}
	for i := 0; i < len(value.text); i++ {
		if !isDigit(int(value.text[i])) {
			return 0, wrong(value.text)
		}
	}
	number, err := strconv.ParseUint(value.text, 10, 64)
	if err != nil {
		return 0, wrong(value.text)
	}
	return number, nil
}

func (f *jsonFields) array(name string) ([]jsonValue, error) {
	value, err := f.required(name)
	if err != nil {
		return nil, err
	}
	if value.kind != jsonArray {
		return nil, badJSON("the field %q of %s must be an array, found %s", name, f.what, value.kind)
	}
	return value.items, nil
}

func (f *jsonFields) object(name string) ([]jsonField, error) {
	value, err := f.required(name)
	if err != nil {
		return nil, err
	}
	if value.kind != jsonObject {
		return nil, badJSON("the field %q of %s must be an object, found %s", name, f.what, value.kind)
	}
	return value.fields, nil
}

// finish rejects any field that was not read.
func (f *jsonFields) finish() error {
	for i, field := range f.fields {
		if !f.taken[i] {
			return badJSON("%s has an unknown field %q", f.what, field.name)
		}
	}
	return nil
}

// appendJSONString writes a string as JSON. The text is valid UTF-8.
func appendJSONString(out []byte, text string) []byte {
	out = append(out, '"')
	for _, r := range text {
		switch {
		case r == '"':
			out = append(out, `\"`...)
		case r == '\\':
			out = append(out, `\\`...)
		case r == '\b':
			out = append(out, `\b`...)
		case r == '\f':
			out = append(out, `\f`...)
		case r == '\n':
			out = append(out, `\n`...)
		case r == '\r':
			out = append(out, `\r`...)
		case r == '\t':
			out = append(out, `\t`...)
		case r < 0x20:
			out = fmt.Appendf(out, `\u%04x`, r)
		default:
			out = utf8.AppendRune(out, r)
		}
	}
	return append(out, '"')
}

// jsonObjectWriter writes one object: its fields in the order they are added.
type jsonObjectWriter struct {
	out   []byte
	first bool
}

func beginJSONObject(out []byte) *jsonObjectWriter {
	return &jsonObjectWriter{out: append(out, '{'), first: true}
}

// field starts a field. Its value is appended to w.out next.
func (w *jsonObjectWriter) field(name string) {
	if !w.first {
		w.out = append(w.out, ',')
	}
	w.first = false
	w.out = appendJSONString(w.out, name)
	w.out = append(w.out, ':')
}

func (w *jsonObjectWriter) string(name, value string) {
	w.field(name)
	w.out = appendJSONString(w.out, value)
}

func (w *jsonObjectWriter) number(name string, value uint64) {
	w.field(name)
	w.out = strconv.AppendUint(w.out, value, 10)
}

func (w *jsonObjectWriter) end() []byte {
	return append(w.out, '}')
}
