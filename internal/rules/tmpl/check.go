// SPDX-License-Identifier: AGPL-3.0-or-later

package tmpl

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/template/parse"
)

// checker walks a parsed template and refuses everything it does not know, so
// a feature that a later Go version adds is refused too.
type checker struct {
	username  bool
	password  bool // leave names out of problems: one could be a password
	path      bool // the text is an OU path
	extra     map[string]bool
	used      map[string]bool // fields anywhere in the template
	usedExtra map[string]bool // the names after .Extra
	problems  []error
}

func newChecker(scope Scope) *checker {
	c := &checker{username: scope.Username, password: scope.Password, extra: map[string]bool{}, used: map[string]bool{}, usedExtra: map[string]bool{}}
	for _, name := range scope.Extra {
		c.extra[name] = true
	}
	return c
}

// unknown reports a name that is not allowed.
func (c *checker) unknown(kind, name, help string) {
	if c.password {
		c.problem("unknown %s: %s", kind, help)
	} else {
		c.problem("unknown %s %s: %s", kind, name, help)
	}
}

func (c *checker) problem(format string, args ...any) {
	c.problems = append(c.problems, fmt.Errorf(format, args...))
}

func (c *checker) list(list *parse.ListNode) {
	if list == nil {
		return
	}
	for _, node := range list.Nodes {
		switch node := node.(type) {
		case *parse.TextNode:
			if c.path && strings.Contains(string(node.Text), "//") {
				c.problem("an OU path can't have an empty part between two slashes")
			}
		case *parse.ActionNode:
			c.pipe(node.Pipe)
			appendCall(node.Pipe, outputFunc)
		case *parse.IfNode:
			c.condition(node.Pipe)
			appendCall(node.Pipe, filledFunc)
			c.list(node.List)
			c.list(node.ElseList)
		default:
			c.problem("only fields, functions and if/else are allowed inside {{ }}: loops, with and other templates are not")
		}
	}
}

// appendCall adds "| name" to the end of a pipe.
func appendCall(pipe *parse.PipeNode, name string) {
	pipe.Cmds = append(pipe.Cmds, &parse.CommandNode{
		NodeType: parse.NodeCommand,
		Pos:      pipe.Pos,
		Args:     []parse.Node{parse.NewIdentifier(name).SetPos(pipe.Pos)},
	})
}

// condition allows only a single field after if.
func (c *checker) condition(pipe *parse.PipeNode) {
	if len(pipe.Decl) == 0 && len(pipe.Cmds) == 1 && len(pipe.Cmds[0].Args) == 1 {
		if field, ok := pipe.Cmds[0].Args[0].(*parse.FieldNode); ok {
			c.field(field)
			return
		}
	}
	c.problem("if can only check whether one field is filled in, such as {{ if .Preferred }}")
}

func (c *checker) pipe(pipe *parse.PipeNode) {
	if len(pipe.Decl) > 0 {
		c.problem("variables are not allowed")
	}
	for i, cmd := range pipe.Cmds {
		piped := i > 0
		if name, ok := cmd.Args[0].(*parse.IdentifierNode); ok {
			c.call(name.Ident, cmd.Args[1:], piped)
			continue
		}
		if piped {
			c.problem("only a function can follow |")
			continue
		}
		if len(cmd.Args) > 1 {
			c.problem("a value can't be followed by another value: use | and a function")
		}
		c.text(cmd.Args[0])
	}
}

func (c *checker) call(name string, args []parse.Node, piped bool) {
	kinds, ok := signatures[name]
	if !ok {
		c.unknown("function", strconv.Quote(name), "use lower, upper, initial, slug, max, first, last, pad, replace or default")
		return
	}
	if !piped {
		// The value is written as the last argument instead.
		kinds = append(append([]argument(nil), kinds...), text)
	}
	if len(args) != len(kinds) {
		c.problem("%s has the wrong number of arguments: write it like %s", name, examples[name])
		return
	}
	for i, kind := range kinds {
		c.argument(name, kind, args[i])
	}
}

var examples = map[string]string{
	"lower":   "{{ .Last | lower }}",
	"upper":   "{{ .Last | upper }}",
	"initial": "{{ .First | initial }}",
	"slug":    "{{ .Last | slug }}",
	"max":     "{{ .Last | max 10 }}",
	"first":   "{{ .Last | first 3 }}",
	"last":    "{{ .GradYear | last 2 }}",
	"pad":     "{{ .StudentNumber | pad 6 }}",
	"replace": `{{ .School | replace " " "-" }}`,
	"default": "{{ .Preferred | default .First }}",
}

func (c *checker) argument(function string, kind argument, node parse.Node) {
	switch kind {
	case text:
		c.text(node)
	case count:
		number, ok := node.(*parse.NumberNode)
		if ok {
			// Comparing the text refuses 010, which Go reads as 8.
			n, err := strconv.Atoi(number.Text)
			ok = err == nil && n >= 1 && n <= MaxOutput && strconv.Itoa(n) == number.Text
		}
		if !ok {
			c.problem("%s needs a whole number from 1 to 1024: write it like %s", function, examples[function])
		}
	case literal, quoted:
		s, ok := node.(*parse.StringNode)
		if !ok {
			c.problem("%s needs text in quotes: write it like %s", function, examples[function])
		} else if kind == literal && s.Text == "" {
			c.problem("%s can't look for empty text: write it like %s", function, examples[function])
		}
	}
}

// text checks something that stands for text.
func (c *checker) text(node parse.Node) {
	switch node := node.(type) {
	case *parse.FieldNode:
		c.field(node)
	case *parse.StringNode:
	case *parse.PipeNode:
		c.pipe(node)
	case *parse.NumberNode:
		c.problems = append(c.problems, errors.New("a number used as text must be in quotes"))
	case *parse.IdentifierNode:
		c.problem("a function must be in brackets or after |")
	default:
		c.problem("only fields such as .First, text in quotes and functions are allowed inside {{ }}")
	}
}

func (c *checker) field(node *parse.FieldNode) {
	name := node.Ident[0]
	c.used[name] = true
	switch {
	case name == "Extra":
		if len(node.Ident) != 2 {
			c.problem(".Extra needs one column name, such as .Extra.homeroom")
		} else if !c.extra[node.Ident[1]] {
			c.unknown("field", ".Extra."+node.Ident[1], "it is not a mapped extra column")
		} else {
			c.usedExtra[node.Ident[1]] = true
		}
	case name == "Username" && !c.username:
		c.problem(".Username can't be used here, because the username is not known yet")
	case name != "Username" && !fieldNames[name]:
		c.unknown("field", "."+name, "use .First, .Middle, .Last, .Preferred, .Grade, .GradYear, .School, .StudentNumber, .Username or .Extra")
	case len(node.Ident) > 1:
		c.problem(".%s has no fields of its own", name)
	}
}
