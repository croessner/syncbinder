// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package contentline reads and writes the content lines and components that
// iCalendar (RFC 5545, section 3.1) and vCard (RFC 6350, section 3.3) share.
// Values stay as they are in the text; only folding and the encoding of
// parameters (RFC 6868) are undone.
package contentline

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Param is a parameter with its values.
type Param struct {
	Name   string // upper case
	Values []string
}

// Property is one content line.
type Property struct {
	Group  string // vCard only
	Name   string // upper case
	Params []Param
	Value  string // raw, with its escapes
}

// Component is what stands between BEGIN and END.
type Component struct {
	Name       string // upper case
	Properties []Property
	Components []*Component
}

// Limits bound what one text may hold.
type Limits struct {
	Bytes, Properties, Depth int
}

// DefaultLimits suit one object of a calendar or an address book.
var DefaultLimits = Limits{Bytes: 10 << 20, Properties: 100_000, Depth: 4}

// ErrSyntax is a text that breaks the grammar; the error names the line.
var ErrSyntax = errors.New("syntax error")

// ErrTooLarge is a text beyond the limits.
var ErrTooLarge = errors.New("too large")

func syntax(line int, what string) error { return fmt.Errorf("line %d: %w: %s", line, ErrSyntax, what) }

// Parse reads all components of text.
func Parse(text string, l Limits) ([]*Component, error) {
	switch {
	case len(text) > l.Bytes:
		return nil, ErrTooLarge
	case !utf8.ValidString(text):
		return nil, syntax(1, "not UTF-8")
	}

	var (
		all   []*Component
		open  []*Component
		count int
		r     = reader{rest: strings.TrimPrefix(text, "\ufeff")}
	)

	for {
		line, n, ok := r.next()
		if !ok {
			break
		}

		if strings.TrimSpace(line) == "" {
			continue
		}

		p, err := parseLine(line)
		if err != nil {
			return nil, syntax(n, err.Error())
		}

		if count++; count > l.Properties {
			return nil, ErrTooLarge
		}

		switch {
		case p.Name == "BEGIN":
			c := &Component{Name: strings.ToUpper(strings.TrimSpace(p.Value))}

			if len(open) >= l.Depth {
				return nil, ErrTooLarge
			}

			if len(open) == 0 {
				all = append(all, c)
			} else {
				outer := open[len(open)-1]
				outer.Components = append(outer.Components, c)
			}

			open = append(open, c)
		case len(open) == 0:
			return nil, syntax(n, "a property outside of a component")
		case p.Name == "END":
			if open[len(open)-1].Name != strings.ToUpper(strings.TrimSpace(p.Value)) {
				return nil, syntax(n, "END does not match BEGIN")
			}

			open = open[:len(open)-1]
		default:
			c := open[len(open)-1]
			c.Properties = append(c.Properties, p)
		}
	}

	if len(open) != 0 {
		return nil, syntax(r.line, "a component without END")
	}

	return all, nil
}

// reader unfolds lines.
type reader struct {
	rest string
	line int // number of the last line read
}

func (r *reader) physical() (string, bool) {
	if r.rest == "" {
		return "", false
	}

	r.line++

	line, rest, _ := strings.Cut(r.rest, "\n")
	r.rest = rest

	return strings.TrimSuffix(line, "\r"), true
}

func (r *reader) next() (line string, number int, ok bool) {
	line, ok = r.physical()
	number = r.line

	if !ok || r.rest == "" || r.rest[0] != ' ' && r.rest[0] != '\t' {
		return line, number, ok
	}

	var b strings.Builder

	b.WriteString(line)

	for r.rest != "" && (r.rest[0] == ' ' || r.rest[0] == '\t') {
		more, _ := r.physical()
		b.WriteString(more[1:])
	}

	return b.String(), number, true
}

// IsName reports whether s can be the name of a property, parameter or component.
func IsName(s string) bool {
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}

	return s != ""
}

func parseLine(line string) (Property, error) {
	var p Property

	end := strings.IndexAny(line, ";:")
	if end < 0 {
		return p, errors.New("no colon")
	}

	name := line[:end]
	if group, after, ok := strings.Cut(name, "."); ok {
		if !IsName(group) {
			return p, errors.New("invalid group")
		}

		p.Group, name = group, after
	}

	if !IsName(name) {
		return p, errors.New("invalid name")
	}

	p.Name = strings.ToUpper(name)
	rest := line[end:]

	for rest[0] == ';' {
		var (
			param Param
			err   error
		)

		if param, rest, err = parseParam(rest[1:]); err != nil {
			return p, err
		}

		p.add(param)
	}

	p.Value = rest[1:]

	if strings.ContainsFunc(p.Value, func(c rune) bool { return c < ' ' && c != '\t' || c == 0x7f }) {
		return p, errors.New("a control character")
	}

	return p, nil
}

func (p *Property) add(n Param) {
	for i := range p.Params {
		if p.Params[i].Name == n.Name {
			p.Params[i].Values = append(p.Params[i].Values, n.Values...)

			return
		}
	}

	p.Params = append(p.Params, n)
}

// parseParam reads one parameter. The rest begins with ";" or ":".
func parseParam(s string) (Param, string, error) {
	end := strings.IndexAny(s, "=;:")
	if end < 0 || !IsName(s[:end]) {
		return Param{}, "", errors.New("invalid parameter")
	}

	p := Param{Name: strings.ToUpper(s[:end])}

	// vCard 2.1 wrote types without a name, and some programs still do.
	if s[end] != '=' {
		return Param{Name: "TYPE", Values: []string{s[:end]}}, s[end:], nil
	}

	s = s[end:]
	for s[0] == '=' || s[0] == ',' {
		s = s[1:]

		var value string

		if strings.HasPrefix(s, `"`) {
			quoted, rest, ok := strings.Cut(s[1:], `"`)
			if !ok {
				return p, "", errors.New("a quote is not closed")
			}

			value, s = quoted, rest
		} else {
			end := strings.IndexAny(s, ",;:")
			if end < 0 {
				return p, "", errors.New("no colon")
			}

			value, s = s[:end], s[end:]
		}

		p.Values = append(p.Values, decodeParam.Replace(value))

		if s == "" || !strings.ContainsRune(",;:", rune(s[0])) {
			return p, "", errors.New("invalid parameter value")
		}
	}

	return p, s, nil
}

var (
	decodeParam = strings.NewReplacer("^n", "\n", "^^", "^", "^'", `"`)
	encodeParam = strings.NewReplacer("\r\n", "^n", "\n", "^n", "^", "^^", `"`, "^'")
)

// Param returns the first value of a parameter, "" without one.
func (p *Property) Param(name string) string {
	if v := p.ParamValues(name); len(v) > 0 {
		return v[0]
	}

	return ""
}

// ParamValues returns all values of a parameter.
func (p *Property) ParamValues(name string) []string {
	for i := range p.Params {
		if p.Params[i].Name == name {
			return p.Params[i].Values
		}
	}

	return nil
}

// With returns p with a parameter added.
func (p Property) With(name string, values ...string) Property {
	p.Params = slices.Clone(p.Params)
	p.add(Param{Name: name, Values: values})

	return p
}

// Drop removes the parameters whose name begins with prefix from all properties.
func (c *Component) Drop(prefix string) {
	for i := range c.Properties {
		p := &c.Properties[i]
		p.Params = slices.DeleteFunc(p.Params, func(q Param) bool { return strings.HasPrefix(q.Name, prefix) })
	}

	for _, in := range c.Components {
		in.Drop(prefix)
	}
}

// Get returns the first property with a name, nil without one.
func (c *Component) Get(name string) *Property {
	for i := range c.Properties {
		if c.Properties[i].Name == name {
			return &c.Properties[i]
		}
	}

	return nil
}

// Value returns the raw value of the first property with a name.
func (c *Component) Value(name string) string {
	if p := c.Get(name); p != nil {
		return p.Value
	}

	return ""
}

// Add appends a property without parameters.
func (c *Component) Add(name, value string) { c.Append(Property{Name: name, Value: value}) }

// Append appends a property.
func (c *Component) Append(p Property) { c.Properties = append(c.Properties, p) }

// String writes the component, folded to lines of at most 75 bytes.
func (c *Component) String() string {
	var b strings.Builder

	c.write(&b)

	return b.String()
}

func (c *Component) write(b *strings.Builder) {
	fold(b, "BEGIN:"+c.Name)

	for i := range c.Properties {
		fold(b, c.Properties[i].String())
	}

	for _, inner := range c.Components {
		inner.write(b)
	}

	fold(b, "END:"+c.Name)
}

// String is the content line without folding and line break.
func (p *Property) String() string {
	var b strings.Builder

	if p.Group != "" {
		b.WriteString(p.Group + ".")
	}

	b.WriteString(p.Name)

	for _, param := range p.Params {
		b.WriteString(";" + param.Name + "=")

		for i, v := range param.Values {
			if i > 0 {
				b.WriteByte(',')
			}

			v = strings.Map(func(c rune) rune {
				if c < ' ' && c != '\n' && c != '\t' || c == 0x7f {
					return -1
				}

				return c
			}, v)
			v = encodeParam.Replace(v)

			// The conversion draft demands quotes for JSPTR.
			if strings.ContainsAny(v, ",;: ") || param.Name == "JSPTR" {
				v = `"` + v + `"`
			}

			b.WriteString(v)
		}
	}

	b.WriteByte(':')
	b.WriteString(strings.Map(printable, oneLine.Replace(p.Value)))

	return b.String()
}

// printable removes the characters that Parse refuses in a value.
func printable(c rune) rune {
	if c < ' ' && c != '\t' || c == 0x7f {
		return -1
	}

	return c
}

// oneLine keeps a value that was not escaped from starting a new line.
var oneLine = strings.NewReplacer("\r\n", `\n`, "\n", `\n`, "\r", "")

func fold(b *strings.Builder, line string) {
	const width = 75

	for limit := width; len(line) > limit; limit = width - 1 {
		cut := limit
		for !utf8.RuneStart(line[cut]) {
			cut--
		}

		b.WriteString(line[:cut] + "\r\n ")
		line = line[cut:]
	}

	b.WriteString(line + "\r\n")
}

// Escape encodes a text value.
func Escape(s string) string { return escape.Replace(s) }

var escape = strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`, "\r", "")

// Unescape decodes a text value.
func Unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}

	var b strings.Builder

	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])

			continue
		}

		i++

		switch s[i] {
		case 'n', 'N':
			b.WriteByte('\n')
		case '\\', ';', ',', ':', '"':
			b.WriteByte(s[i])
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}

	return b.String()
}

// Split cuts a raw value at each separator that is not escaped. The parts keep
// their escapes.
func Split(s string, separator byte) []string {
	var parts []string

	begin := 0

	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case separator:
			parts = append(parts, s[begin:i])
			begin = i + 1
		}
	}

	return append(parts, s[begin:])
}
