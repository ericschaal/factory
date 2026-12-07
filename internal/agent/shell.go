package agent

import (
	"path/filepath"
	"regexp"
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

// texts is each command as a rule's specifier is matched against it.
func (sh shellInfo) texts() []string {
	if len(sh.cmds) == 0 {
		return nil
	}
	texts := make([]string, len(sh.cmds))
	for i, c := range sh.cmds {
		texts[i] = c.text()
	}
	return texts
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

	var (
		text, glob strings.Builder
		dynamic    bool
		splittable bool
	)
	var walkParts func(parts []syntax.WordPart, inDbl bool)
	walkParts = func(parts []syntax.WordPart, inDbl bool) {
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				s := unescapeLit(p.Value, inDbl)
				text.WriteString(s)
				if inDbl {
					glob.WriteString(pattern.QuoteMeta(s, 0))
				} else {
					glob.WriteString(p.Value)
				}
			case *syntax.SglQuoted:
				val := p.Value
				if p.Dollar {
					decoded, err := expand.Literal(nil, &syntax.Word{Parts: []syntax.WordPart{p}})
					if err != nil {
						dynamic = true
						sh.opaque = true
					} else {
						val = decoded
					}
				}
				text.WriteString(val)
				glob.WriteString(pattern.QuoteMeta(val, 0))
			case *syntax.DblQuoted:
				if p.Dollar {
					// $"..." translates via TEXTDOMAIN at runtime.
					dynamic = true
				}
				walkParts(p.Parts, true)
			case *syntax.CmdSubst:
				sh.substitutes = true
				sh.walkStmts(p.Stmts, depth+1)
				text.WriteString(substituted)
				dynamic = true
				splittable = splittable || !inDbl
			case *syntax.ProcSubst:
				sh.substitutes = true
				sh.walkStmts(p.Stmts, depth+1)
				text.WriteString(substituted)
				dynamic = true
			case *syntax.ParamExp:
				sh.walkNode(p, depth)
				text.WriteString(printNode(p))
				dynamic = true
				splittable = splittable || !inDbl || hasMultiWordParam(p)
			case *syntax.ArithmExp:
				if p.X != nil {
					sh.walkNode(p.X, depth)
				}
				text.WriteString(printNode(p))
				dynamic = true
				splittable = splittable || !inDbl
			case *syntax.ExtGlob:
				text.WriteString(p.Op.String() + p.Pattern.Value + ")")
				dynamic, splittable = true, true
			default:
				text.WriteString(printNode(p))
				dynamic, splittable = true, true
			}
		}
	}
	walkParts(w.Parts, false)
	if hasBrace || pattern.HasMeta(glob.String(), 0) {
		dynamic, splittable = true, true
	}
	return shellWord{text: text.String(), dynamic: dynamic, splittable: splittable}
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

var assignRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

func set(words ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range words {
		m[w] = true
	}
	return m
}

// wrappers run the command that follows their options, each with the
// options that take the next word as their value.
var wrappers = map[string]map[string]bool{
	"env": set("-u", "--unset", "-C", "--chdir", "-P", "-S", "--split-string"), "command": nil, "builtin": nil,
	"exec": set("-a"), "nohup": nil, "time": set("-f", "-o"),
	"sudo": set("-u", "-g", "-h", "-C", "-p", "-U", "-D", "-r", "-t"), "doas": set("-u", "-C"),
	"xargs": set("-n", "-I", "-J", "-L", "-P", "-d", "-s", "-E", "-a"), "timeout": set("-s", "--signal", "-k", "--kill-after"),
	"nice": set("-n"), "ionice": set("-c", "-n", "-p"), "stdbuf": set("-i", "-o", "-e"),
}

var shells = set("sh", "bash", "zsh", "dash", "ksh", "mksh", "ash", "rbash", "rzsh", "rksh", "csh", "tcsh", "fish")

// shellValueOptions are a shell's options that take the next word as their value.
var shellValueOptions = set("-o", "+o", "-O", "+O", "--rcfile", "--init-file", "--emulate")

// gitValueOptions are git's global options that take the next word.
var gitValueOptions = set("-C", "-c", "--git-dir", "--work-tree",
	"--namespace", "--exec-path", "--config-env", "--super-prefix", "--attr-source")

// add normalizes one simple command's words and records it, with any scripts it
// runs through a shell, eval, or env -S.
func (sh *shellInfo) add(words []shellWord, depth int, acts bool) {
	var (
		fromXargs    bool
		sawAfterXarg bool
		xargsReplace string
	)
	for len(words) > 0 {
		if words[0].dynamic {
			sh.opaque = true
			sh.addCmd(words)
			return
		}
		name := filepath.Base(words[0].text)
		if !isWrapper(name) {
			break
		}
		acts = true
		sawAfterXarg = sawAfterXarg || fromXargs
		fromXargs = fromXargs || name == "xargs"
		words = words[1:]
		opts := wrappers[name]
		afterDash := false
		for len(words) > 0 {
			w := words[0]
			if w.splittable {
				// An unquoted expansion in wrapper option/assignment position can
				// split into extra arguments or the wrapped command itself.
				sh.opaque = true
				sh.addCmd(words)
				return
			}
			if !afterDash && !w.dynamic && w.text == "--" {
				words = words[1:]
				afterDash = true
				if name == "env" || name == "sudo" {
					continue
				}
				break
			}
			isAssign := (name == "env" || name == "sudo") && assignRE.MatchString(w.text)
			isOpt := !afterDash && !w.dynamic && strings.HasPrefix(w.text, "-")
			if !isOpt && !isAssign {
				break
			}
			if isAssign {
				words = words[1:]
				continue
			}
			flag, inline, hasInline, takesVal := parseWrapperFlag(opts, w.text)
			if name == "env" && (flag == "-S" || flag == "--split-string") && hasInline {
				sh.parseEnvSplit(inline, words[1:], depth)
				words = nil
				break
			}
			if name == "xargs" {
				if rep, ok := xargsInlineReplace(flag, inline, hasInline, w.text); ok {
					xargsReplace = rep
					words = words[1:]
					continue
				}
			}
			if takesVal {
				if len(words) < 2 {
					words = words[1:]
					break
				}
				val := words[1]
				if val.splittable {
					sh.opaque = true
					sh.addCmd(words)
					return
				}
				if name == "env" && (flag == "-S" || flag == "--split-string") {
					if val.dynamic {
						sh.opaque = true
					} else {
						sh.parseEnvSplit(val.text, words[2:], depth)
					}
					words = nil
					break
				}
				if name == "xargs" && (flag == "-I" || flag == "-J") {
					if val.dynamic {
						sh.opaque = true
					} else {
						xargsReplace = val.text
					}
				}
				words = words[2:]
				continue
			}
			words = words[1:]
		}
		if name == "timeout" && len(words) > 0 {
			if words[0].splittable {
				sh.opaque = true
				sh.addCmd(words)
				return
			}
			words = words[1:] // the duration
		}
	}
	if len(words) == 0 {
		if fromXargs && sawAfterXarg {
			// e.g. `echo 'git push' | xargs env` reads the command from stdin.
			sh.opaque = true
		}
		if acts {
			sh.addEmpty()
		}
		return
	}
	if fromXargs {
		if xargsReplace != "" {
			for i := range words {
				if strings.Contains(words[i].text, xargsReplace) {
					words[i].dynamic, words[i].splittable = true, true
				}
			}
		} else {
			// xargs appends arguments read from stdin to the wrapped command.
			words = append(words, shellWord{text: substituted, dynamic: true, splittable: true})
		}
	}
	if words[0].dynamic {
		sh.opaque = true
		sh.addCmd(words)
		return
	}
	if strings.Contains(words[0].text, "/") {
		words = append([]shellWord{{text: filepath.Base(words[0].text)}}, words[1:]...)
	}
	switch words[0].text {
	case "eval":
		rest := dropLeadingDashDash(words[1:])
		if anyDynamic(rest) {
			sh.opaque = true
		} else {
			sh.parse(joinWords(rest), depth+1)
		}
	case "source", ".":
		rest := dropLeadingDashDash(words[1:])
		if len(rest) == 0 || rest[0].dynamic || isStdinPath(rest[0].text) {
			sh.opaque = true
		}
	case "git":
		words = append([]shellWord{words[0]}, sh.stripGitOptions(words[1:])...)
	default:
		if shells[words[0].text] {
			sh.parseShellInvocation(words, depth)
		}
	}
	sh.addCmd(words)
}

func (sh *shellInfo) stripGitOptions(rest []shellWord) []shellWord {
	for len(rest) > 0 && !rest[0].dynamic && strings.HasPrefix(rest[0].text, "-") {
		opt := rest[0].text
		if opt == "--" {
			break
		}
		if gitValueOptions[opt] {
			if len(rest) < 2 {
				return rest[1:]
			}
			if rest[1].splittable {
				// Unquoted expansion could word-split into the option value and a subcommand.
				return rest[1:]
			}
			if (opt == "-c" || opt == "--config-env") && isGitAlias(rest[1].text) {
				sh.opaque = true
			}
			rest = rest[2:]
			continue
		}
		if (strings.HasPrefix(opt, "-c") && isGitAlias(opt[2:])) ||
			(strings.HasPrefix(opt, "--config-env=") && isGitAlias(opt[len("--config-env="):])) {
			sh.opaque = true
		}
		rest = rest[1:]
	}
	return rest
}

func isGitAlias(val string) bool {
	return strings.HasPrefix(strings.ToLower(val), "alias.")
}

// parseEnvSplit handles env -S / --split-string, combining the split string
// with any trailing arguments so `env -S 'git' push` is inspected as `git push`.
func (sh *shellInfo) parseEnvSplit(splitStr string, rest []shellWord, depth int) {
	if anyDynamic(rest) || strings.ContainsRune(splitStr, '\\') {
		// env -S has its own backslash escapes (such as \_ for space) that differ from bash.
		sh.opaque = true
		return
	}
	var b strings.Builder
	b.WriteString("env ")
	b.WriteString(splitStr)
	for _, w := range rest {
		q, err := syntax.Quote(w.text, syntax.LangBash)
		if err != nil {
			sh.opaque = true
			return
		}
		b.WriteByte(' ')
		b.WriteString(q)
	}
	sh.parse(b.String(), depth+1)
}

// parseShellInvocation inspects a shell command (sh, bash, zsh, dash, ksh, ...)
// to parse its -c script or mark it opaque when it executes from stdin or a
// dynamic script/option.
func (sh *shellInfo) parseShellInvocation(words []shellWord, depth int) {
	shell := words[0].text
	zshLike := shell == "zsh" || shell == "rzsh" || shell == "ksh" || shell == "rksh" || shell == "mksh"
	opaque := true // until a static -c script or a safe static script file shows what it runs
	var command, stdin bool
	i := 1
	for ; i < len(words); i++ {
		w := words[i]
		if w.dynamic {
			sh.opaque = true
			return
		}
		a := w.text
		if a == "--" || a == "-" || a == "+" || a == "+-" {
			i++
			break
		}
		if shell == "fish" {
			if rest, ok := strings.CutPrefix(a, "--init-command="); ok {
				sh.parse(rest, depth+1)
				continue
			}
			if a == "-C" || a == "--init-command" {
				if i+1 >= len(words) || words[i+1].dynamic {
					sh.opaque = true
					return
				}
				sh.parse(words[i+1].text, depth+1)
				i++
				continue
			}
		}
		if (shell == "ksh" || shell == "rksh") && a == "-R" {
			if i+1 < len(words) && words[i+1].splittable {
				sh.opaque = true
				return
			}
			i++
			continue
		}
		if shellValueOptions[a] {
			if i+1 < len(words) {
				val := words[i+1]
				if val.splittable || ((a == "--rcfile" || a == "--init-file") && (val.dynamic || isStdinPath(val.text))) {
					sh.opaque = true
					return
				}
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "--") || strings.HasPrefix(a, "+-") {
			continue
		}
		if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
			break
		}
		plus := a[0] == '+'
		if zshLike {
			endOpts := false
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'o':
					if j == len(a)-1 {
						if i+1 < len(words) && words[i+1].splittable {
							sh.opaque = true
							return
						}
						i++
					}
					// In zsh/ksh, characters after -o in the same word are the option name.
					j = len(a)
				case '-':
					// zsh stacked -- (e.g. -c-) ends options.
					endOpts = true
					j = len(a)
				case 'b':
					endOpts = endOpts || shell == "zsh" || shell == "rzsh"
				case 'c':
					command = command || !plus
				case 's':
					stdin = stdin || !plus
				}
			}
			if endOpts {
				i++
				break
			}
			continue
		}
		// bash, sh and dash scan short option clusters letter by letter,
		// consuming one following word per o or O.
		valueArgs := 0
		for j := 1; j < len(a); j++ {
			switch a[j] {
			case 'o', 'O':
				valueArgs++
			case 'c':
				command = command || !plus
			case 's':
				stdin = stdin || !plus
			}
		}
		for range valueArgs {
			if i+1 < len(words) && words[i+1].splittable {
				sh.opaque = true
				return
			}
			i++
		}
	}
	if i < len(words) {
		w := words[i]
		if command {
			if w.dynamic {
				opaque = true
			} else {
				sh.parse(w.text, depth+1)
				opaque = stdin
			}
		} else if !stdin {
			opaque = w.dynamic || isStdinPath(w.text)
		}
	}
	// Only ever set: a later command must not clear an earlier one's.
	sh.opaque = sh.opaque || opaque
}

// parseWrapperFlag parses a wrapper option token under getopt short-option
// clustering and --flag=val rules, returning the matched value-taking flag,
// any inline value attached to it, and whether it consumes the next word.
func parseWrapperFlag(opts map[string]bool, opt string) (flag, inline string, hasInline, takesVal bool) {
	if strings.HasPrefix(opt, "--") {
		if opts[opt] {
			return opt, "", false, true
		}
		if f, v, ok := strings.Cut(opt, "="); ok {
			return f, v, true, false
		}
		return opt, "", false, false
	}
	if opts == nil || len(opt) < 2 || opt[0] != '-' {
		return opt, "", false, false
	}
	for j := 1; j < len(opt); j++ {
		f := "-" + opt[j:j+1]
		if opts[f] {
			if j+1 < len(opt) {
				return f, opt[j+1:], true, false
			}
			return f, "", false, true
		}
	}
	return opt, "", false, false
}

// xargsInlineReplace extracts the replacement string from inline xargs flags
// (-I{}, -J%, -i, -iSTR, --replace, --replace=STR).
func xargsInlineReplace(flag, inline string, hasInline bool, raw string) (string, bool) {
	if flag == "--replace" {
		if inline == "" {
			return "{}", true
		}
		return inline, true
	}
	if (flag == "-I" || flag == "-J") && hasInline {
		return inline, true
	}
	// GNU xargs -i[STR] takes an optional attached replacement string (default "{}").
	if !hasInline && len(raw) >= 2 && raw[0] == '-' && raw[1] != '-' {
		if _, rest, ok := strings.Cut(raw[1:], "i"); ok {
			if rest == "" {
				return "{}", true
			}
			return rest, true
		}
	}
	return "", false
}

func dropLeadingDashDash(words []shellWord) []shellWord {
	if len(words) > 0 && !words[0].dynamic && words[0].text == "--" {
		return words[1:]
	}
	return words
}

func (sh *shellInfo) addCmd(words []shellWord) {
	sh.cmds = append(sh.cmds, shellCmd{words: words})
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

func isStdinPath(s string) bool {
	return s == "/dev/stdin" || strings.HasPrefix(s, "/dev/fd/") || strings.HasPrefix(s, "/proc/self/fd/") || strings.Contains(s, substituted)
}

func isWrapper(name string) bool {
	_, ok := wrappers[name]
	return ok
}

func allDigits(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}
