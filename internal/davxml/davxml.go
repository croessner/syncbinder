// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package davxml reads and writes the XML of WebDAV, CalDAV and CardDAV.
package davxml

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// The namespaces in use.
const (
	DAV        = "DAV:"
	CalDAV     = "urn:ietf:params:xml:ns:caldav"
	CardDAV    = "urn:ietf:params:xml:ns:carddav"
	Server     = "http://calendarserver.org/ns/"
	Apple      = "http://apple.com/ns/ical/"
	SyncBinder = "urn:syncbinder:dav"
	xmlSpace   = "http://www.w3.org/XML/1998/namespace"
)

var prefixes = map[string]string{DAV: "D", CalDAV: "C", CardDAV: "A", Server: "S", Apple: "I", SyncBinder: "B"}

// Name is the name of an element or an attribute.
type Name = xml.Name

// Node is an element.
type Node struct {
	Name     Name
	Attrs    []xml.Attr
	Text     string // all text directly in the element
	Children []*Node

	// before is the text between the element and the one before it, after the text
	// behind the last child. Only an element that was read has them.
	before, after string
}

// ErrSyntax is a text that is not the XML that is expected.
var ErrSyntax = errors.New("invalid XML")

const (
	maxDepth = 64
	maxNodes = 100_000
)

// Parse reads a document. An empty one is nil.
func Parse(r io.Reader) (*Node, error) { return ParseUpTo(r, maxNodes) }

// ParseUpTo is Parse with another limit of elements.
func ParseUpTo(r io.Reader, most int) (*Node, error) {
	var (
		dec   = xml.NewDecoder(r)
		root  *Node
		stack []*Node
		nodes int
	)

	for {
		t, err := dec.Token()
		if err != nil {
			return ended(root, len(stack) == 0, err)
		}

		switch t := t.(type) {
		case xml.Directive:
			return nil, fmt.Errorf("%w: a document type is not allowed", ErrSyntax)
		case xml.StartElement:
			if nodes++; nodes > most || len(stack) >= maxDepth || root != nil && len(stack) == 0 {
				return nil, fmt.Errorf("%w: too many elements", ErrSyntax)
			}

			n := start(t)
			if stack = append(stack, n); len(stack) == 1 {
				root = n
			} else {
				stack[len(stack)-2].put(n)
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Text += string(t)
				stack[len(stack)-1].after += string(t)
			} else if !blank(string(t), root == nil) {
				return nil, fmt.Errorf("%w: text outside of the document", ErrSyntax)
			}
		}
	}
}

// ended is what remains when there is nothing more to read.
func ended(root *Node, whole bool, err error) (*Node, error) {
	if whole && errors.Is(err, io.EOF) {
		return root, nil
	}

	return nil, fmt.Errorf("%w: %w", ErrSyntax, err)
}

// blank reports whether text may stand outside of the document: space, and a byte
// order mark at the very beginning.
func blank(text string, first bool) bool {
	if first {
		text = strings.TrimPrefix(text, "\uFEFF")
	}

	return strings.Trim(text, " \t\r\n") == ""
}

func start(t xml.StartElement) *Node {
	n := &Node{Name: t.Name}

	for _, a := range t.Attr {
		if a.Name.Space != "xmlns" && a.Name.Local != "xmlns" {
			n.Attrs = append(n.Attrs, a)
		}
	}

	return n
}

// put adds a child that was read.
func (n *Node) put(child *Node) {
	child.before, n.after = n.after, ""
	n.Add(child)
}

// New makes an element with children.
func New(space, local string, children ...*Node) *Node {
	return &Node{Name: Name{Space: space, Local: local}, Children: children}
}

// Text makes an element with text.
func Text(space, local, text string) *Node {
	return &Node{Name: Name{Space: space, Local: local}, Text: text}
}

// Href makes a DAV:href with an address that is encoded already.
func Href(address string) *Node { return Text(DAV, "href", address) }

// With returns the element with an attribute added.
func (n *Node) With(name, value string) *Node {
	n.Attrs = append(n.Attrs, xml.Attr{Name: Name{Local: name}, Value: value})

	return n
}

// Add appends children.
func (n *Node) Add(children ...*Node) *Node {
	n.Children = append(n.Children, children...)

	return n
}

// Is reports whether the element has this name.
func (n *Node) Is(space, local string) bool {
	return n != nil && n.Name.Space == space && n.Name.Local == local
}

// Get returns the first child with a name, nil without one.
func (n *Node) Get(space, local string) *Node {
	if n == nil {
		return nil
	}

	if i := slices.IndexFunc(n.Children, func(c *Node) bool { return c.Is(space, local) }); i >= 0 {
		return n.Children[i]
	}

	return nil
}

// All returns the children with a name.
func (n *Node) All(space, local string) (found []*Node) {
	if n == nil {
		return nil
	}

	for _, c := range n.Children {
		if c.Is(space, local) {
			found = append(found, c)
		}
	}

	return found
}

// Attr returns the value of an attribute.
func (n *Node) Attr(name string) (string, bool) {
	for _, a := range n.Attrs {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value, true
		}
	}

	return "", false
}

// Language is the value of xml:lang, "" without one.
func (n *Node) Language() string {
	for _, a := range n.Attrs {
		if (a.Name.Space == xmlSpace || a.Name.Space == "xml") && a.Name.Local == "lang" {
			return a.Value
		}
	}

	return ""
}

// Value is the text without the space around it.
func (n *Node) Value() string {
	if n == nil {
		return ""
	}

	return strings.TrimSpace(n.Text)
}

// Document writes n as a document of its own.
func (n *Node) Document() []byte {
	var b strings.Builder

	b.WriteString(xml.Header)
	n.write(&b, true)

	return []byte(b.String())
}

// String writes the element with the namespaces it needs, so that it can stand
// anywhere.
func (n *Node) String() string {
	var b strings.Builder

	n.write(&b, true)

	return b.String()
}

func tag(name Name) (text, declared string) {
	if name.Space == "" {
		return name.Local, ` xmlns=""`
	}

	if p, ok := prefixes[name.Space]; ok {
		return p + ":" + name.Local, ""
	}

	return "X:" + name.Local, ` xmlns:X="` + escape(name.Space, true) + `"`
}

func (n *Node) used(all map[string]bool) {
	if _, ok := prefixes[n.Name.Space]; ok {
		all[n.Name.Space] = true
	}

	for _, c := range n.Children {
		c.used(all)
	}
}

func (n *Node) write(b *strings.Builder, top bool) {
	name, declared := tag(n.Name)

	b.WriteString("<" + name + declared)

	if top {
		all := map[string]bool{}
		n.used(all)

		for _, space := range []string{DAV, CalDAV, CardDAV, Server, Apple, SyncBinder} {
			if all[space] {
				b.WriteString(` xmlns:` + prefixes[space] + `="` + space + `"`)
			}
		}
	}

	for i, a := range n.Attrs {
		switch a.Name.Space {
		case "":
			b.WriteString(" " + a.Name.Local + `="` + escape(a.Value, true) + `"`)
		case xmlSpace, "xml":
			b.WriteString(" xml:" + a.Name.Local + `="` + escape(a.Value, true) + `"`)
		default:
			p := fmt.Sprintf("Y%d", i)
			b.WriteString(" xmlns:" + p + `="` + escape(a.Name.Space, true) + `" ` + p + ":" + a.Name.Local + `="` + escape(a.Value, true) + `"`)
		}
	}

	if n.Text == "" && len(n.Children) == 0 {
		b.WriteString("/>")

		return
	}

	b.WriteString(">")
	n.contents(b)
	b.WriteString("</" + name + ">")
}

// contents writes the text and the children in their order.
func (n *Node) contents(b *strings.Builder) {
	// Space between elements means nothing, unless there is text as well.
	mixed := len(n.Children) == 0 || strings.TrimSpace(n.Text) != ""
	read := n.after != "" || slices.ContainsFunc(n.Children, func(c *Node) bool { return c.before != "" })

	if mixed && !read {
		b.WriteString(escape(n.Text, false))
	}

	for _, c := range n.Children {
		if mixed && read {
			b.WriteString(escape(c.before, false))
		}

		c.write(b, false)
	}

	if mixed && read {
		b.WriteString(escape(n.after, false))
	}
}

var (
	inText      = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#13;")
	inAttribute = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#13;", "\n", "&#10;", "\t", "&#9;", `"`, "&quot;")
)

// escape encodes text. Characters that XML 1.0 cannot hold become U+FFFD.
func escape(s string, attribute bool) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && !strings.ContainsRune("\t\n\r", r) || r == 0xFFFE || r == 0xFFFF {
			return '\uFFFD'
		}

		return r
	}, s)

	if attribute {
		return inAttribute.Replace(s)
	}

	return inText.Replace(s)
}
