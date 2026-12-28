// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

const secretsHint = "store it with 'enrollwright secrets set NAME'"

const credentialMessage = "credentials are not allowed in this file; remove it and " + secretsHint

// checker walks the YAML nodes by hand, because decoding into a struct would
// stop at some mistakes, lose line numbers and repeat values in its errors.
type checker struct {
	file     string
	problems Problems
}

func (c *checker) add(line int, key, message string) {
	c.problems = append(c.problems, Problem{File: c.file, Line: max(line, 1), Key: key, Message: message})
}

func (c *checker) sorted() Problems {
	slices.SortStableFunc(c.problems, func(a, b Problem) int { return a.Line - b.Line })
	return c.problems
}

// document returns the top node, or nil after recording why there isn't one.
func (c *checker) document(data []byte) *yaml.Node {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	switch err := decoder.Decode(&doc); {
	case errors.Is(err, io.EOF):
		c.add(1, "", "the file is empty; docs/SPEC.md has an example")
		return nil
	case err != nil:
		c.syntax(err)
		return nil
	}
	var next yaml.Node
	switch err := decoder.Decode(&next); {
	case err == nil:
		c.add(next.Line, "", "only one YAML document is allowed; remove the '---' line and what follows it")
	case !errors.Is(err, io.EOF):
		c.syntax(err)
	}
	if len(doc.Content) != 1 {
		c.add(1, "", "the file is empty; docs/SPEC.md has an example")
		return nil
	}
	return doc.Content[0]
}

// syntax leaves out the parser's own message, which can repeat text from the
// file.
func (c *checker) syntax(err error) {
	line := 1
	var loadErr *yaml.LoadError
	if errors.As(err, &loadErr) {
		line = loadErr.Mark.Line
	}
	c.add(line, "", "not valid YAML at or just before this line; check the indentation, colons and quotes. "+
		`Use 'single quotes' for templates and Windows paths`)
}

// section is a mapping whose keys have been checked.
type section struct {
	c      *checker
	path   string
	line   int
	broken bool // already reported, so say nothing about missing keys
	fields map[string]*yaml.Node
}

// section reads a mapping, and reports unknown and repeated keys.
func (c *checker) section(node *yaml.Node, path string, line int, allowed ...string) *section {
	s := &section{c: c, path: path, line: line, fields: map[string]*yaml.Node{}}
	if node.Kind != yaml.MappingNode {
		s.broken = true
		c.wrong(node, path, "these keys: "+strings.Join(allowed, ", "))
		return s
	}
	lines := map[string]int{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, val := node.Content[i], node.Content[i+1]
		keyPath := s.join(keyName(key))
		if key.Kind != yaml.ScalarNode || !slices.Contains(allowed, key.Value) {
			if c.credentials(key, val, keyPath) {
				continue
			}
			c.add(key.Line, keyPath, "unknown key; allowed here: "+strings.Join(allowed, ", "))
			continue
		}
		if first, repeated := lines[key.Value]; repeated {
			c.add(key.Line, keyPath, fmt.Sprintf("already set on line %d; set each key once", first))
			continue
		}
		lines[key.Value] = key.Line
		s.fields[key.Value] = val
	}
	return s
}

func (s *section) join(key string) string {
	if s.path == "" {
		return key
	}
	return s.path + "." + key
}

// section reads a mapping inside this one. If it is left out, its required keys
// are still reported.
func (s *section) section(key string, allowed ...string) *section {
	node := s.fields[key]
	if node == nil {
		return &section{c: s.c, path: s.join(key), line: s.line, broken: s.broken}
	}
	// "password: hunter2" is a credential, not a badly written section.
	if node.Kind == yaml.ScalarNode && node.ShortTag() != "!!null" && credentialKey(key) {
		s.c.add(node.Line, s.join(key), credentialMessage+". Allowed here: "+strings.Join(allowed, ", "))
		return &section{c: s.c, path: s.join(key), line: node.Line, broken: true}
	}
	return s.c.section(node, s.join(key), node.Line, allowed...)
}

type item struct {
	node *yaml.Node
	path string
}

// list reads a list. If it is required, it must have at least one item.
func (s *section) list(key, allowed string, isRequired bool) []item {
	node := s.fields[key]
	if node == nil {
		if isRequired {
			s.missing(key, allowed)
		}
		return nil
	}
	if node.Kind != yaml.SequenceNode || (isRequired && len(node.Content) == 0) {
		s.c.wrong(node, s.join(key), allowed)
		return nil
	}
	items := make([]item, len(node.Content))
	for i, n := range node.Content {
		items[i] = item{n, fmt.Sprintf("%s[%d]", s.join(key), i)}
	}
	return items
}

type entry struct {
	key  string
	path string
	node *yaml.Node
}

// entries reads a mapping whose keys the district chooses. It reports keys that
// are repeated or that parseKey refuses.
func (s *section) entries(key, allowed, allowedKeys string, parseKey func(string) (string, bool)) []entry {
	node := s.fields[key]
	if node == nil {
		return nil
	}
	path := s.join(key)
	if node.Kind != yaml.MappingNode {
		s.c.wrong(node, path, allowed)
		return nil
	}
	var entries []entry
	lines := map[string]int{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		k, val := node.Content[i], node.Content[i+1]
		keyPath := path + "." + keyName(k)
		if k.Kind == yaml.ScalarNode && s.c.credentials(k, val, keyPath) {
			continue
		}
		name, ok := parseKey(k.Value)
		if k.Kind != yaml.ScalarNode || !ok {
			s.c.add(k.Line, keyPath, "this name is not allowed; use "+allowedKeys)
			continue
		}
		if first, repeated := lines[name]; repeated {
			s.c.add(k.Line, keyPath, fmt.Sprintf("already set on line %d; set each key once", first))
			continue
		}
		lines[name] = k.Line
		entries = append(entries, entry{name, keyPath, val})
	}
	return entries
}

func (s *section) missing(key, allowed string) {
	if !s.broken {
		s.c.add(s.line, s.join(key), "required but missing; use "+allowed)
	}
}

// required reads one value into dst, and reports it if it is left out.
func required[T any](s *section, key, allowed string, dst *T, parse func(string) (T, bool)) {
	if s.fields[key] == nil {
		s.missing(key, allowed)
		return
	}
	optional(s, key, allowed, dst, parse)
}

// optional reads one value into dst, which keeps its default if the key is left
// out. It returns false if the value is not valid.
func optional[T any](s *section, key, allowed string, dst *T, parse func(string) (T, bool)) bool {
	node := s.fields[key]
	if node == nil {
		return true
	}
	v, ok := value(s.c, node, s.join(key), allowed, parse)
	if ok {
		*dst = v
	}
	return ok
}

func value[T any](c *checker, node *yaml.Node, path, allowed string, parse func(string) (T, bool)) (T, bool) {
	var zero T
	if node.Kind != yaml.ScalarNode || node.ShortTag() == "!!null" {
		c.wrong(node, path, allowed)
		return zero, false
	}
	if credentialValue(node.Value) {
		c.add(node.Line, path, credentialMessage+". Allowed here: "+allowed)
		return zero, false
	}
	v, ok := parse(node.Value)
	if !ok {
		c.wrong(node, path, allowed)
		return zero, false
	}
	return v, true
}

// wrong reports a value that is not allowed, without repeating it.
func (c *checker) wrong(node *yaml.Node, path, allowed string) {
	switch {
	case node.Kind == yaml.AliasNode:
		c.add(node.Line, path, "YAML aliases (*name) are not supported; write the value out. Use "+allowed)
	case node.Kind == yaml.ScalarNode && node.ShortTag() == "!!null":
		c.add(node.Line, path, "has no value; use "+allowed)
	default:
		c.add(node.Line, path, "not allowed; use "+allowed)
	}
}

// credentials reports credentials at or below an unknown key. It returns true
// if the key itself is one.
func (c *checker) credentials(key, val *yaml.Node, path string) bool {
	// A switch such as "reset_password: true" is a misspelled key.
	isSwitch := val.Kind == yaml.ScalarNode && val.ShortTag() == "!!bool"
	if (credentialKey(key.Value) && !isSwitch) || (val.Kind == yaml.ScalarNode && credentialValue(val.Value)) {
		c.add(key.Line, path, credentialMessage)
		return true
	}
	c.nestedCredentials(val, path)
	return false
}

func (c *checker) nestedCredentials(node *yaml.Node, path string) {
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			c.credentials(key, node.Content[i+1], path+"."+keyName(key))
		}
	case yaml.SequenceNode:
		for i, n := range node.Content {
			itemPath := fmt.Sprintf("%s[%d]", path, i)
			if n.Kind == yaml.ScalarNode && credentialValue(n.Value) {
				c.add(n.Line, itemPath, credentialMessage)
			}
			c.nestedCredentials(n, itemPath)
		}
	}
}

var (
	credentialKeyPattern = regexp.MustCompile(`password|passwd|passphrase|pwd|secret|token|credential|(api|private|access|account)key`)

	// A private key, or an address with a password such as sftp://user:pw@host.
	credentialValuePattern = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY|"private_key"|://[^/\s:@]*:[^/\s@]+@`)
)

func credentialKey(key string) bool {
	key = strings.NewReplacer("_", "", "-", "", " ", "", ".", "").Replace(strings.ToLower(key))
	return credentialKeyPattern.MatchString(key)
}

func credentialValue(value string) bool {
	return credentialValuePattern.MatchString(value)
}

var plainKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// keyName returns a key as it can safely be shown on one line.
func keyName(key *yaml.Node) string {
	switch {
	case key.Kind != yaml.ScalarNode:
		return "(not a plain key)"
	case plainKey.MatchString(key.Value):
		return key.Value
	default:
		return strconv.Quote(key.Value)
	}
}
