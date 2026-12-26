package bind

import (
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// command is one simple command of a line, with its leading assignments.
type command struct {
	env   map[string]string
	words []string
	// done says that the line's status 0 is this command's own: it is not
	// followed by one that hides how it ended, except a pipe into head, tail or
	// cat.
	done bool
	// piped says that status 0 is a pager's instead, so a failure shows only in
	// the output; cut, that the pager may have dropped the end of the output, and
	// with it the failure.
	piped, cut bool
}

// is reports whether c starts with words.
func (c command) is(words ...string) bool {
	if len(c.words) < len(words) {
		return false
	}
	for i, w := range words {
		if c.words[i] != w {
			return false
		}
	}
	return true
}

// parse splits a command line into its simple commands (DH-LIB-SHELLQUOTE-R1,
// R2). Only literal words count: a line with anything the shell would expand or
// redirect, 2>&1 aside, or with more than one line of text, is not analysable.
// powershell also refuses the characters that mean something else there.
func parse(line string, powershell bool) ([]command, bool) {
	line = strings.TrimSpace(line)
	if strings.ContainsAny(line, "\r\n\x00") || powershell && strings.ContainsAny(line, "\\`{") {
		return nil, false
	}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "")
	if err != nil {
		return nil, false
	}
	var cmds []command
	for i, s := range f.Stmts {
		if !walk(s, i == len(f.Stmts)-1, &cmds) {
			return nil, false
		}
	}
	return cmds, true
}

// walk appends s's commands to out; done is command.done for s as a whole.
func walk(s *syntax.Stmt, done bool, out *[]command) bool {
	if s.Negated || s.Coprocess || s.Disown {
		return false
	}
	done = done && !s.Background
	for _, r := range s.Redirs {
		to, ok := literal(r.Word)
		if !ok || r.Op != syntax.DplOut || r.N == nil || r.N.Value != "2" || to != "1" {
			return false
		}
	}
	switch c := s.Cmd.(type) {
	case *syntax.CallExpr:
		cmd := command{env: map[string]string{}, done: done}
		for _, a := range c.Assigns {
			if a.Append || a.Naked || a.Index != nil || a.Array != nil {
				return false
			}
			v, ok := "", true
			if a.Value != nil {
				v, ok = literal(a.Value)
			}
			if !ok {
				return false
			}
			cmd.env[a.Name.Value] = v
		}
		for _, w := range c.Args {
			v, ok := literal(w)
			if !ok {
				return false
			}
			cmd.words = append(cmd.words, v)
		}
		*out = append(*out, cmd)
		return true
	case *syntax.BinaryCmd:
		switch c.Op {
		case syntax.AndStmt:
			return walk(c.X, done, out) && walk(c.Y, done, out)
		case syntax.OrStmt:
			return walk(c.X, false, out) && walk(c.Y, false, out)
		case syntax.Pipe, syntax.PipeAll:
			var to []command
			if !walk(c.Y, done, &to) || len(to) != 1 {
				return false
			}
			passes := pager(to[0])
			if !walk(c.X, done && passes, out) {
				return false
			}
			if !passes {
				*out = append(*out, to[0])
				return true
			}
			// What a pipe reads is one command here: a group is not analysable.
			last := &(*out)[len(*out)-1]
			last.piped, last.cut = true, last.cut || to[0].is("head")
			return true
		}
	}
	return false
}

// lines are the ways to give head and tail a number of lines, as one or two
// words.
var lines = regexp.MustCompile(`^(?:-[0-9]+|(?:-n ?|--lines[= ])[+-]?[0-9]+)$`)

// pager reports whether c passes on whole lines of what it is piped and nothing
// else: cat, or head or tail with at most a number of lines. Any other word can
// be a file, whose text is not the piped command's, and a number of bytes can cut
// an address into another one.
func pager(c command) bool {
	args := c.words[min(1, len(c.words)):]
	if len(args) > 0 && args[len(args)-1] == "-" { // standard input
		args = args[:len(args)-1]
	}
	switch {
	case c.is("cat"):
		return len(args) == 0
	case c.is("head"), c.is("tail"):
		return len(args) == 0 || lines.MatchString(strings.Join(args, " "))
	}
	return false
}

// literal is the text of a word no part of which the shell expands.
func literal(w *syntax.Word) (string, bool) {
	if w == nil {
		return "", false
	}
	var b strings.Builder
	for i, p := range w.Parts {
		switch p := p.(type) {
		case *syntax.Lit:
			if i == 0 && strings.HasPrefix(p.Value, "~") || !unescape(&b, p.Value, false) {
				return "", false
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, q := range p.Parts {
				l, ok := q.(*syntax.Lit)
				if !ok || p.Dollar || !unescape(&b, l.Value, true) {
					return "", false
				}
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// unescape writes s, a literal as the parser keeps it, without its backslashes;
// false for a glob or a brace outside quotes.
func unescape(b *strings.Builder, s string, quoted bool) bool {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s) && (!quoted || strings.IndexByte("$`\"\\", s[i+1]) >= 0):
			i++
			b.WriteByte(s[i])
		case !quoted && strings.IndexByte("*?[{", c) >= 0:
			return false
		default:
			b.WriteByte(c)
		}
	}
	return true
}
