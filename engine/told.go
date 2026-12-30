package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/platform-engineering-labs/orbital-go/tree"
)

// What a Treefile tells a tree, by namespace: its config. A namespace is
// settings, each a name, what its value is written as and the value as
// text, as a tree's database keeps what it was told.

// plainName reports whether text is letters, digits, - and _, and . too
// where dot, and is not empty.
func plainName(text string, dot bool) bool {
	for _, c := range []byte(text) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		case dot && c == '.':
		default:
			return false
		}
	}
	return text != ""
}

// shortest returns a number that is no integer as JSON has it: the fewest
// digits that say it, with a fraction, or an exponent where it is very large
// or very small.
func shortest(number float64) string {
	sign := ""
	if math.Signbit(number) {
		sign, number = "-", -number
	}
	if number == 0 {
		return sign + "0.0"
	}
	// d.ddde±xx: the digits, and where the point is among them
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(number, 'e', -1, 64), "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	power, _ := strconv.Atoi(exponent)
	point := power + 1
	zeros := func(count int) string { return strings.Repeat("0", count) }
	switch {
	case point >= len(digits) && point <= 16:
		return sign + digits + zeros(point-len(digits)) + ".0"
	case point > 0 && point <= 16:
		return sign + digits[:point] + "." + digits[point:]
	case point > -5 && point <= 0:
		return sign + "0." + zeros(-point) + digits
	case len(digits) == 1:
		return sign + digits + "e" + strconv.Itoa(power)
	}
	return sign + digits[:1] + "." + digits[1:] + "e" + strconv.Itoa(power)
}

// isWhole reports whether a number that [evaluatedValue] gave is an integer.
func isWhole(number json.Number) bool { return !strings.ContainsAny(string(number), ".eE") }

// numberValue returns a number as it evaluates: an integer as it is written,
// and any other number as [shortest] has it. One that is written as an
// integer is one where it is no more than an integer of 64 bits holds.
func numberValue(number json.Number) (json.Number, error) {
	text := string(number)
	if !strings.ContainsAny(text, ".eE") && text != "-0" {
		if _, err := strconv.ParseInt(text, 10, 64); err == nil {
			return number, nil
		}
		if _, err := strconv.ParseUint(text, 10, 64); err == nil {
			return number, nil
		}
	}
	float, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(float, 0) || math.IsNaN(float) {
		return "", fmt.Errorf("%s is not a number that can be held", text)
	}
	return json.Number(shortest(float)), nil
}

// evaluatedValue returns a value as it evaluates, with each number in it as
// [numberValue] has it. A number that Go has as its own is taken as one that
// was evaluated.
func evaluatedValue(value any) (any, error) {
	switch value := value.(type) {
	case nil, bool, string:
		return value, nil
	case json.Number:
		return numberValue(value)
	case float64:
		if math.IsInf(value, 0) || math.IsNaN(value) {
			return nil, fmt.Errorf("%v is not a number that can be held", value)
		}
		return json.Number(shortest(value)), nil
	case int:
		return json.Number(strconv.Itoa(value)), nil
	case int64:
		return json.Number(strconv.FormatInt(value, 10)), nil
	case uint64:
		return json.Number(strconv.FormatUint(value, 10)), nil
	case []any:
		all := make([]any, 0, len(value))
		for _, one := range value {
			held, err := evaluatedValue(one)
			if err != nil {
				return nil, err
			}
			all = append(all, held)
		}
		return all, nil
	case map[string]any:
		all := make(map[string]any, len(value))
		for name, one := range value {
			held, err := evaluatedValue(one)
			if err != nil {
				return nil, err
			}
			all[name] = held
		}
		return all, nil
	}
	return nil, fmt.Errorf("%T is not a value a Treefile evaluates to", value)
}

// decimal returns a number that may be no integer as a setting has one: in
// full, and with its fraction.
func decimal(number json.Number) string {
	float, _ := strconv.ParseFloat(string(number), 64)
	written := strconv.FormatFloat(float, 'f', -1, 64)
	if strings.Contains(written, ".") {
		return written
	}
	return written + ".0"
}

// toldJSON returns a value that [evaluatedValue] gave as JSON with no space
// in it, the keys of an object in the order of their names, and every
// character as it is but for what JSON must escape.
func toldJSON(value any) string {
	var out strings.Builder
	text := func(text string) {
		out.WriteByte('"')
		for _, c := range []byte(text) {
			switch {
			case c == '"':
				out.WriteString(`\"`)
			case c == '\\':
				out.WriteString(`\\`)
			case c == '\b':
				out.WriteString(`\b`)
			case c == '\f':
				out.WriteString(`\f`)
			case c == '\n':
				out.WriteString(`\n`)
			case c == '\r':
				out.WriteString(`\r`)
			case c == '\t':
				out.WriteString(`\t`)
			case c < 0x20:
				fmt.Fprintf(&out, `\u%04x`, c)
			default:
				out.WriteByte(c)
			}
		}
		out.WriteByte('"')
	}
	var write func(value any)
	write = func(value any) {
		switch value := value.(type) {
		case nil:
			out.WriteString("null")
		case bool:
			out.WriteString(strconv.FormatBool(value))
		case json.Number:
			out.WriteString(string(value))
		case string:
			text(value)
		case []any:
			out.WriteByte('[')
			for index, one := range value {
				if index > 0 {
					out.WriteByte(',')
				}
				write(one)
			}
			out.WriteByte(']')
		case map[string]any:
			out.WriteByte('{')
			for index, name := range slices.Sorted(maps.Keys(value)) {
				if index > 0 {
					out.WriteByte(',')
				}
				text(name)
				out.WriteByte(':')
				write(value[name])
			}
			out.WriteByte('}')
		}
	}
	write(value)
	return out.String()
}

// readTold reads what a Treefile says the tree is told from what it
// evaluates to: a mapping of namespaces, each a mapping of names to values.
//
//   - A string, an integer, a number and a Boolean are settings of that
//     kind. Anything else, a listing say, is other, and its value is JSON.
//   - What is null is not said.
//
// It is nil where nothing is told.
func readTold(told any) (map[string][]tree.Setting, error) {
	if told == nil {
		return nil, nil
	}
	namespaces, isMapping := told.(map[string]any)
	if !isMapping {
		return nil, invalidTreefile("`config` in the Treefile must be a mapping")
	}
	config := map[string][]tree.Setting{}
	for _, namespace := range slices.Sorted(maps.Keys(namespaces)) {
		if !plainName(namespace, false) {
			return nil, invalidTreefile("%q is not a namespace: letters, digits, `-` and `_`", namespace)
		}
		if slices.Contains(ReservedNamespaces, namespace) {
			return nil, invalidTreefile("the namespace `%s` is the tree's own, and is not said in a Treefile", namespace)
		}
		var settings map[string]any
		switch said := namespaces[namespace].(type) {
		case map[string]any:
			settings = said
		case []any:
			// one with nothing said of it evaluates to no members at all
			if len(said) != 0 {
				return nil, invalidTreefile("the namespace `%s` must be settings, each by its name", namespace)
			}
		default:
			return nil, invalidTreefile("the namespace `%s` must be settings, each by its name", namespace)
		}
		all := []tree.Setting{}
		for _, name := range slices.Sorted(maps.Keys(settings)) {
			if !plainName(name, true) {
				return nil, invalidTreefile("%q in the namespace `%s` is not a name: letters, digits, `-`, `_` and `.`", name, namespace)
			}
			value, err := evaluatedValue(settings[name])
			if err != nil {
				return nil, invalidTreefile("`%s` in the namespace `%s`: %v", name, namespace, err)
			}
			setting := tree.Setting{Name: name}
			switch value := value.(type) {
			case nil:
				continue
			case string:
				setting.Kind, setting.Value = "String", value
			case bool:
				setting.Kind, setting.Value = "Boolean", strconv.FormatBool(value)
			case json.Number:
				if isWhole(value) {
					setting.Kind, setting.Value = "Int", string(value)
				} else {
					setting.Kind, setting.Value = "Float", decimal(value)
				}
			default:
				setting.Kind, setting.Value = "other", toldJSON(value)
			}
			all = append(all, setting)
		}
		config[namespace] = all
	}
	return config, nil
}

// settingValue is a setting's value as a Treefile evaluates to it. What is
// not what its kind says is said as the text it is.
func settingValue(setting tree.Setting) any {
	text := setting.Value
	switch setting.Kind {
	case "String":
	case "Boolean":
		if text == "true" || text == "false" {
			return text == "true"
		}
	case "Int":
		if whole, err := strconv.ParseInt(text, 10, 64); err == nil {
			return json.Number(strconv.FormatInt(whole, 10))
		}
		// one over the most a signed one can be is an integer still
		if whole, err := strconv.ParseUint(text, 10, 64); err == nil {
			return json.Number(strconv.FormatUint(whole, 10))
		}
	case "Float":
		// as it is written in tens, and no other way
		if strings.ContainsAny(text, "xXpP_") {
			break
		}
		float, err := strconv.ParseFloat(text, 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			break
		}
		// one that is no number at all is nothing
		if math.IsInf(float, 0) || math.IsNaN(float) {
			return nil
		}
		return json.Number(shortest(float))
	default:
		decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
		decoder.UseNumber()
		var parsed any
		if err := decoder.Decode(&parsed); err != nil {
			break
		}
		if _, more := decoder.Token(); more != io.EOF {
			break
		}
		if value, err := evaluatedValue(parsed); err == nil {
			return value
		}
	}
	return text
}

// PklKeywords are the words Pkl keeps for itself, and those it keeps for
// later: none is a name as it is.
var PklKeywords = []string{
	"abstract",
	"amends",
	"as",
	"case",
	"class",
	"const",
	"delete",
	"else",
	"extends",
	"external",
	"false",
	"fixed",
	"for",
	"function",
	"hidden",
	"if",
	"import",
	"in",
	"is",
	"let",
	"local",
	"module",
	"new",
	"nothing",
	"null",
	"open",
	"out",
	"outer",
	"override",
	"protected",
	"read",
	"record",
	"super",
	"switch",
	"this",
	"throw",
	"trace",
	"true",
	"typealias",
	"unknown",
	"vararg",
	"when",
	"_",
}

// member is a name as a member of an object is written: as it is where it
// is a name Pkl takes, and between backticks where it is not, or is a word
// Pkl keeps for itself.
func member(name string) string {
	plain := name != ""
	for index, c := range []byte(name) {
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		if !letter && (index == 0 || c < '0' || c > '9') {
			plain = false
		}
	}
	if plain && !slices.Contains(PklKeywords, name) {
		return name
	}
	return "`" + name + "`"
}

// writtenPkl is a value as Pkl writes one: a listing and a mapping are new
// ones, with what they hold written the same way.
func writtenPkl(value any) string {
	inside := func(what string, inner []string) string {
		if len(inner) == 0 {
			return "new " + what + " {}"
		}
		return "new " + what + " { " + strings.Join(inner, "; ") + " }"
	}
	switch value := value.(type) {
	case bool:
		return strconv.FormatBool(value)
	case json.Number:
		if isWhole(value) {
			return string(value)
		}
		return decimal(value)
	case string:
		return quotedPkl(value)
	case []any:
		var inner []string
		for _, one := range value {
			inner = append(inner, writtenPkl(one))
		}
		return inside("Listing", inner)
	case map[string]any:
		var inner []string
		for _, name := range slices.Sorted(maps.Keys(value)) {
			inner = append(inner, "["+quotedPkl(name)+"] = "+writtenPkl(value[name]))
		}
		return inside("Mapping", inner)
	}
	return "null"
}
