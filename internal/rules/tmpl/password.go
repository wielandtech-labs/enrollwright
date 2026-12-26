// SPDX-License-Identifier: AGPL-3.0-or-later

package tmpl

import "text/template/parse"

// variety says how far some output depends on the student.
type variety int

const (
	fixed      variety = iota // can be the same text for everyone
	maybeBlank                // from the student, but often blank
	varies                    // always from the student
)

// listVariety finds the variety of a list that has passed the checker. A list
// varies if any part that is always printed does.
func listVariety(list *parse.ListNode) variety {
	result := fixed
	if list == nil {
		return result
	}
	for _, node := range list.Nodes {
		switch node := node.(type) {
		case *parse.ActionNode:
			result = max(result, pipeVariety(node.Pipe))
		case *parse.IfNode:
			result = max(result, min(listVariety(node.List), listVariety(node.ElseList)))
		}
	}
	return result
}

func pipeVariety(pipe *parse.PipeNode) variety {
	result := fixed
	for i, cmd := range pipe.Cmds {
		name, isCall := cmd.Args[0].(*parse.IdentifierNode)
		if i == 0 {
			// The value is the last argument, or the only thing there.
			result = nodeVariety(cmd.Args[len(cmd.Args)-1])
		}
		// With default, some students get the fallback instead.
		if isCall && name.Ident == "default" && result != fixed {
			result = nodeVariety(cmd.Args[1])
		}
	}
	return result
}

func nodeVariety(node parse.Node) variety {
	switch node := node.(type) {
	case *parse.PipeNode:
		return pipeVariety(node)
	case *parse.FieldNode:
		switch node.Ident[0] {
		case "Middle", "Preferred", "Extra":
			return maybeBlank
		}
		return varies
	}
	return fixed
}
