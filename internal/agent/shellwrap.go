package agent

import (
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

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
	u := unwrapper{sh: sh, depth: depth, words: words}
	if !u.unwrap() {
		return
	}
	words = u.words
	if len(words) == 0 {
		if u.fromXargs && u.sawAfterXarg {
			// e.g. `echo 'git push' | xargs env` reads the command from stdin.
			sh.opaque = true
		}
		if acts || u.wrapped {
			sh.addEmpty()
		}
		return
	}
	if u.fromXargs {
		words = u.xargsArgs(words)
	}
	if words[0].dynamic {
		sh.addOpaque(words)
		return
	}
	if strings.Contains(words[0].text, "/") {
		words = append([]shellWord{{text: filepath.Base(words[0].text)}}, words[1:]...)
	}
	sh.addCmd(sh.inspectProgram(words, depth))
}

// inspectProgram looks into a command whose program runs or names other
// code (eval, source, a shell, git), and returns the words to record for it.
func (sh *shellInfo) inspectProgram(words []shellWord, depth int) []shellWord {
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
		return append([]shellWord{words[0]}, sh.stripGitOptions(words[1:])...)
	default:
		if shells[words[0].text] {
			sh.parseShellInvocation(words, depth)
		}
	}
	return words
}

// optStep is what scanning one option of a wrapper or a shell decided.
type optStep int

const (
	optNext  optStep = iota // consumed; another option may follow
	optEnd                  // the options end here
	optAbort                // cannot be checked statically; the command is opaque
)

// unwrapper drops a command's leading wrappers and their options, leaving
// in words the command they run.
type unwrapper struct {
	sh           *shellInfo
	depth        int
	words        []shellWord
	wrapped      bool // a wrapper was dropped
	fromXargs    bool
	sawAfterXarg bool   // another wrapper follows xargs
	xargsReplace string // xargs's replacement string (-I, -J, -i, --replace), if any
}

// unwrap reports false when it recorded the command as opaque instead.
func (u *unwrapper) unwrap() bool {
	for len(u.words) > 0 {
		if u.words[0].dynamic {
			u.sh.addOpaque(u.words)
			return false
		}
		name := filepath.Base(u.words[0].text)
		if !isWrapper(name) {
			break
		}
		u.wrapped = true
		u.sawAfterXarg = u.sawAfterXarg || u.fromXargs
		u.fromXargs = u.fromXargs || name == "xargs"
		u.words = u.words[1:]
		if !u.options(name) {
			return false
		}
		if name == "timeout" && len(u.words) > 0 {
			if u.words[0].splittable {
				u.sh.addOpaque(u.words)
				return false
			}
			u.words = u.words[1:] // the duration
		}
	}
	return true
}

// options drops the options and assignments that follow the wrapper name,
// and reports false when it recorded the command as opaque instead.
func (u *unwrapper) options(name string) bool {
	takesAssigns := name == "env" || name == "sudo"
	afterDash := false
	for len(u.words) > 0 {
		w := u.words[0]
		if w.splittable {
			// An unquoted expansion in wrapper option/assignment position can
			// split into extra arguments or the wrapped command itself.
			u.sh.addOpaque(u.words)
			return false
		}
		if !afterDash && !w.dynamic && w.text == "--" {
			u.words = u.words[1:]
			afterDash = true
			if takesAssigns {
				continue
			}
			return true
		}
		if takesAssigns && assignRE.MatchString(w.text) {
			u.words = u.words[1:]
			continue
		}
		if afterDash || w.dynamic || !strings.HasPrefix(w.text, "-") {
			return true
		}
		switch u.option(name) {
		case optEnd:
			return true
		case optAbort:
			return false
		}
	}
	return true
}

// option drops the option at the head of words, with its value.
func (u *unwrapper) option(name string) optStep {
	opt := u.words[0].text
	flag, inline, hasInline, takesVal := parseWrapperFlag(wrappers[name], opt)
	envSplit := name == "env" && (flag == "-S" || flag == "--split-string")
	if envSplit && hasInline {
		u.sh.parseEnvSplit(inline, u.words[1:], u.depth)
		u.words = nil
		return optEnd
	}
	if name == "xargs" {
		if rep, ok := xargsInlineReplace(flag, inline, hasInline, opt); ok {
			u.xargsReplace = rep
			u.words = u.words[1:]
			return optNext
		}
	}
	if !takesVal {
		u.words = u.words[1:]
		return optNext
	}
	if len(u.words) < 2 {
		u.words = u.words[1:]
		return optEnd
	}
	val := u.words[1]
	if val.splittable {
		u.sh.addOpaque(u.words)
		return optAbort
	}
	if envSplit {
		if val.dynamic {
			u.sh.opaque = true
		} else {
			u.sh.parseEnvSplit(val.text, u.words[2:], u.depth)
		}
		u.words = nil
		return optEnd
	}
	if name == "xargs" && (flag == "-I" || flag == "-J") {
		if val.dynamic {
			u.sh.opaque = true
		} else {
			u.xargsReplace = val.text
		}
	}
	u.words = u.words[2:]
	return optNext
}

// xargsArgs marks where xargs puts the arguments it reads from stdin: in
// the words holding its replacement string, or else appended.
func (u *unwrapper) xargsArgs(words []shellWord) []shellWord {
	if u.xargsReplace == "" {
		return append(words, shellWord{text: substituted, dynamic: true, splittable: true})
	}
	for i := range words {
		if strings.Contains(words[i].text, u.xargsReplace) {
			words[i].dynamic, words[i].splittable = true, true
		}
	}
	return words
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

func isStdinPath(s string) bool {
	return s == "/dev/stdin" || strings.HasPrefix(s, "/dev/fd/") || strings.HasPrefix(s, "/proc/self/fd/") || strings.Contains(s, substituted)
}

func isWrapper(name string) bool {
	_, ok := wrappers[name]
	return ok
}
