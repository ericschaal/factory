package agent

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// shellInfo is what a policy needs to know about a command line: every
// command it would run, as Claude Code's rules see a command, and whether
// it redirects output to a file, substitutes a command's output, or runs
// code that cannot be checked statically.
type shellInfo struct {
	cmds        []shellCmd
	writes      bool
	substitutes bool
	opaque      bool
}

// shellCmd is one normalized command's words. An empty slice represents a
// command that acts without naming a program (a redirection, an assignment,
// a bare wrapper, or a shell compound construct like [[ ... ]]).
type shellCmd struct {
	words []shellWord
}

func (c shellCmd) text() string {
	return joinWords(c.words)
}

func (c shellCmd) hasDynamic() bool {
	return anyDynamic(c.words)
}

// shellWord is one word of a parsed command.
type shellWord struct {
	text       string
	dynamic    bool // runtime value is not statically known (expansion, substitution, glob, brace)
	splittable bool // may expand to zero or multiple words (unquoted expansion, glob, brace, "$@")
}

// maxShellDepth bounds nested substitutions, eval and shell -c scripts; deeper
// nesting marks the command opaque, so the policy refuses it.
const maxShellDepth = 8

// parseShell parses a command line with mvdan.cc/sh/v3/syntax and extracts
// every command it would run, including inside $(…), `…`, <(…), >(…),
// unquoted heredocs, sh -c and eval. Each command is normalized so a prefix
// rule sees what runs: leading assignments and wrappers such as env, command
// and xargs dropped, the program's directory dropped, and git's global options
// dropped. Parse errors, excessive nesting, dynamic command names and shell
// scripts read from stdin mark the result opaque.
func parseShell(line string) shellInfo {
	var sh shellInfo
	sh.parse(line, 0)
	return sh
}

const substituted = "$(…)"

func (sh *shellInfo) parse(line string, depth int) {
	if depth > maxShellDepth {
		sh.opaque = true
		sh.addRaw(line)
		return
	}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "")
	if err != nil {
		sh.opaque = true
		sh.addRaw(line)
		return
	}
	sh.walkStmts(f.Stmts, depth)
}

func (sh *shellInfo) walkStmts(stmts []*syntax.Stmt, depth int) {
	if depth > maxShellDepth {
		if len(stmts) > 0 {
			sh.opaque = true
			sh.addRaw(printNode(&syntax.File{Stmts: stmts}))
		}
		return
	}
	for _, s := range stmts {
		if s != nil {
			sh.walkNode(s, depth)
		}
	}
}

func (sh *shellInfo) walkNode(node syntax.Node, depth int) {
	syntax.Walk(node, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Stmt:
			if call, ok := n.Cmd.(*syntax.CallExpr); ok {
				sh.walkCall(call, n.Redirs, depth)
				return false
			}
			sh.walkRedirs(n.Redirs, depth)
			if n.Cmd == nil {
				if len(n.Redirs) > 0 {
					sh.addEmpty()
				}
				return false
			}
			sh.walkNode(n.Cmd, depth)
			switch cmd := n.Cmd.(type) {
			case *syntax.DeclClause, *syntax.ArithmCmd, *syntax.TestClause, *syntax.LetClause:
				sh.addEmpty()
			case *syntax.TimeClause:
				if cmd.Stmt == nil {
					sh.addEmpty()
				}
			}
			return false
		case *syntax.CmdSubst:
			sh.substitutes = true
			sh.walkStmts(n.Stmts, depth+1)
			return false
		case *syntax.ProcSubst:
			sh.substitutes = true
			sh.walkStmts(n.Stmts, depth+1)
			return false
		}
		return true
	})
}

func (sh *shellInfo) walkCall(call *syntax.CallExpr, redirs []*syntax.Redirect, depth int) {
	for _, a := range call.Assigns {
		if a != nil {
			sh.walkNode(a, depth)
		}
	}
	words := make([]shellWord, 0, len(call.Args))
	for _, arg := range call.Args {
		words = append(words, sh.evalWord(arg, depth))
	}
	sh.walkRedirs(redirs, depth)
	sh.add(words, depth, len(call.Assigns) > 0 || len(redirs) > 0)
}

func (sh *shellInfo) walkRedirs(redirs []*syntax.Redirect, depth int) {
	for _, r := range redirs {
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			// mvdan.cc/sh parses substitutions in Hdoc only when the delimiter was unquoted.
			if r.Hdoc != nil {
				sh.walkNode(r.Hdoc, depth)
			}
		case syntax.RdrIn, syntax.WordHdoc, syntax.DplIn:
			if r.Word != nil {
				sh.walkNode(r.Word, depth)
			}
		case syntax.DplOut:
			// >& fd or >&- duplicates or closes a file descriptor; any other word
			// is bash's shorthand for &>, redirecting output to a file.
			w := sh.evalWord(r.Word, depth)
			if w.dynamic || (!isFDTarget(w.text) && !isSafeOutput(w.text)) {
				sh.writes = true
			}
		case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.AppClob,
			syntax.RdrInOut, syntax.RdrAll, syntax.RdrAllClob, syntax.AppAll, syntax.AppAllClob:
			w := sh.evalWord(r.Word, depth)
			if w.dynamic || !isSafeOutput(w.text) {
				sh.writes = true
			}
		default:
			if r.Word != nil {
				sh.walkNode(r.Word, depth)
			}
			sh.writes = true
		}
	}
}

func (sh *shellInfo) evalWord(w *syntax.Word, depth int) shellWord {
	if w == nil {
		return shellWord{}
	}
	copyWord := *w
	hasBrace := syntax.SplitBraces(&copyWord)

	e := wordEval{sh: sh, depth: depth}
	e.parts(w.Parts, false)
	if hasBrace || pattern.HasMeta(e.glob.String(), 0) {
		e.dynamic, e.splittable = true, true
	}
	return shellWord{text: e.text.String(), dynamic: e.dynamic, splittable: e.splittable}
}

// wordEval builds one word's text from its parts, with the same text as a
// glob pattern whose quoted characters are escaped.
type wordEval struct {
	sh         *shellInfo
	depth      int
	text, glob strings.Builder
	dynamic    bool
	splittable bool
}

func (e *wordEval) parts(parts []syntax.WordPart, inDbl bool) {
	for _, part := range parts {
		e.part(part, inDbl)
	}
}

func (e *wordEval) part(part syntax.WordPart, inDbl bool) {
	switch p := part.(type) {
	case *syntax.Lit:
		e.lit(p, inDbl)
	case *syntax.SglQuoted:
		e.sglQuoted(p)
	case *syntax.DblQuoted:
		if p.Dollar {
			// $"..." translates via TEXTDOMAIN at runtime.
			e.dynamic = true
		}
		e.parts(p.Parts, true)
	case *syntax.CmdSubst:
		e.sh.substitutes = true
		e.sh.walkStmts(p.Stmts, e.depth+1)
		e.text.WriteString(substituted)
		e.dynamic = true
		e.splittable = e.splittable || !inDbl
	case *syntax.ProcSubst:
		e.sh.substitutes = true
		e.sh.walkStmts(p.Stmts, e.depth+1)
		e.text.WriteString(substituted)
		e.dynamic = true
	case *syntax.ParamExp:
		e.sh.walkNode(p, e.depth)
		e.text.WriteString(printNode(p))
		e.dynamic = true
		e.splittable = e.splittable || !inDbl || hasMultiWordParam(p)
	case *syntax.ArithmExp:
		if p.X != nil {
			e.sh.walkNode(p.X, e.depth)
		}
		e.text.WriteString(printNode(p))
		e.dynamic = true
		e.splittable = e.splittable || !inDbl
	case *syntax.ExtGlob:
		e.text.WriteString(p.Op.String() + p.Pattern.Value + ")")
		e.dynamic, e.splittable = true, true
	default:
		e.text.WriteString(printNode(p))
		e.dynamic, e.splittable = true, true
	}
}

func (e *wordEval) lit(p *syntax.Lit, inDbl bool) {
	s := unescapeLit(p.Value, inDbl)
	e.text.WriteString(s)
	if inDbl {
		e.glob.WriteString(pattern.QuoteMeta(s, 0))
	} else {
		e.glob.WriteString(p.Value)
	}
}

func (e *wordEval) sglQuoted(p *syntax.SglQuoted) {
	val := p.Value
	if p.Dollar {
		decoded, err := expand.Literal(nil, &syntax.Word{Parts: []syntax.WordPart{p}})
		if err != nil {
			e.dynamic = true
			e.sh.opaque = true
		} else {
			val = decoded
		}
	}
	e.text.WriteString(val)
	e.glob.WriteString(pattern.QuoteMeta(val, 0))
}

// hasMultiWordParam reports whether p can expand to zero or multiple words even
// inside double quotes ("$@", "${arr[@]}", "${!prefix@}").
func hasMultiWordParam(p *syntax.ParamExp) bool {
	multi := false
	syntax.Walk(p, func(n syntax.Node) bool {
		if pe, ok := n.(*syntax.ParamExp); ok {
			if (pe.Param != nil && pe.Param.Value == "@") || pe.Names == syntax.NamesPrefixWords {
				multi = true
				return false
			}
			if w, ok := pe.Index.(*syntax.Word); ok && w.Lit() == "@" {
				multi = true
				return false
			}
		}
		return !multi
	})
	return multi
}

func unescapeLit(s string, inDbl bool) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (!inDbl || strings.IndexByte("$`\"\\", s[i+1]) >= 0) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func printNode(n syntax.Node) string {
	var b strings.Builder
	_ = syntax.NewPrinter().Print(&b, n)
	return b.String()
}

func (sh *shellInfo) addCmd(words []shellWord) {
	sh.cmds = append(sh.cmds, shellCmd{words: words})
}

// addOpaque records a command that cannot be normalized any further.
func (sh *shellInfo) addOpaque(words []shellWord) {
	sh.opaque = true
	sh.addCmd(words)
}

func (sh *shellInfo) addEmpty() {
	sh.cmds = append(sh.cmds, shellCmd{})
}

func (sh *shellInfo) addRaw(line string) {
	sh.cmds = append(sh.cmds, shellCmd{words: []shellWord{{text: line, dynamic: true, splittable: true}}})
}

func joinWords(words []shellWord) string {
	if len(words) == 0 {
		return ""
	}
	parts := make([]string, len(words))
	for i, w := range words {
		parts[i] = w.text
	}
	return strings.Join(parts, " ")
}

func anyDynamic(words []shellWord) bool {
	return slices.ContainsFunc(words, func(w shellWord) bool { return w.dynamic })
}

func isSafeOutput(s string) bool {
	return s == "/dev/null" || s == "/dev/stdout" || s == "/dev/stderr"
}

func isFDTarget(s string) bool {
	if s == "-" || allDigits(s) {
		return true
	}
	return strings.HasSuffix(s, "-") && allDigits(s[:len(s)-1])
}

func allDigits(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}
