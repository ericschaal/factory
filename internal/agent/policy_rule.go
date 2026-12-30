package agent

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// rule is a parsed Claude Code permission rule: Tool or Tool(specifier).
type rule struct {
	tool, spec string
	bare       bool
}

var ruleRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*)(?:\((.*)\))?$`)

func parseRule(s string) (rule, error) {
	m := ruleRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return rule{}, fmt.Errorf("rule %q is not Tool or Tool(specifier)", s)
	}
	return rule{tool: m[1], spec: m[2], bare: !strings.Contains(s, "(")}, nil
}

// matches reports whether rule r covers s for a tool of family f. A
// specifier this code cannot read covers the subject when denying and not
// when allowing, so an odd rule never opens anything.
func (p Policy) matches(r string, f family, s subject, deny bool) bool {
	ru, err := parseRule(r)
	if err != nil {
		return deny
	}
	if !slices.Contains(f.tools, ru.tool) {
		return false
	}
	if ru.bare || ru.spec == "*" {
		return true
	}
	switch f.kind {
	case pathSubject:
		ok, err := doublestar.Match(p.rulePath(ru.spec), s.text)
		if err != nil {
			return deny
		}
		return ok
	case commandSubject:
		return parseBashSpec(ru.spec).covers(s.cmd, deny)
	}
	return deny
}

// rulePath makes a rule's path absolute as Claude Code reads it: "//x" is
// /x, "~/x" is in the home directory, anything else is from the run's
// directory. The result is a doublestar pattern: * within a path element, **
// across them; the home and run directories in it match only themselves.
func (p Policy) rulePath(spec string) string {
	switch {
	case strings.HasPrefix(spec, "//"):
		return path.Clean(spec[1:])
	case strings.HasPrefix(spec, "~/"):
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(escapeGlob(home), spec[2:])
		}
	}
	return filepath.Join(escapeGlob(p.Dir), strings.TrimPrefix(spec, "/"))
}

// escapeGlob quotes doublestar's metacharacters in s, so s matches only
// itself.
func escapeGlob(s string) string {
	var b strings.Builder
	for _, c := range s {
		if strings.ContainsRune(`\*?[]{}`, c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// bashSpec is a Bash rule's specifier with Claude Code's semantics:
// "git push:*" is the command git push with any arguments, as is
// "git push *", a "*" elsewhere is any text, and anything else is that exact
// command.
type bashSpec struct {
	form bashSpecForm
	text string // the command, its prefix or its glob, with single spaces
}

type bashSpecForm int

const (
	exactSpec bashSpecForm = iota
	prefixSpec
	globSpec
)

func parseBashSpec(spec string) bashSpec {
	prefix, ok := strings.CutSuffix(spec, ":*")
	if !ok {
		prefix, ok = strings.CutSuffix(spec, " *")
	}
	if ok {
		return bashSpec{form: prefixSpec, text: strings.Join(strings.Fields(prefix), " ")}
	}
	text := strings.Join(strings.Fields(spec), " ")
	if strings.Contains(text, "*") {
		return bashSpec{form: globSpec, text: text}
	}
	return bashSpec{form: exactSpec, text: text}
}

// matchesText reports whether the specifier covers cmd as written.
// With emptyInner, a "*" between two words may match no word at all.
func (b bashSpec) matchesText(cmd string, emptyInner bool) bool {
	switch b.form {
	case prefixSpec:
		return globMatch(b.text, cmd, emptyInner) || globMatch(b.text+" *", cmd, emptyInner)
	case globSpec:
		return globMatch(b.text, cmd, emptyInner)
	}
	return cmd == b.text
}

// mayMatch reports whether the words could expand at runtime into a command
// the specifier covers.
func (b bashSpec) mayMatch(words []shellWord) bool {
	switch b.form {
	case prefixSpec:
		return wordsMayMatch(strings.Fields(b.text), true, words)
	case globSpec:
		return globWordsMayMatch(b.text, words)
	}
	return wordsMayMatch(strings.Fields(b.text), false, words)
}

// covers reports whether a rule with this specifier applies to cmd. When
// denying, a "*" between two words also matches no word, because the command
// is judged after parseShell dropped words from it (`git -C dir push` is
// judged as `git push`, which `Bash(git * push:*)` is written to catch), and
// dynamic words (expansions, substitutions, globs, braces) match
// conservatively so runtime expansion cannot hide a forbidden command or
// subcommand (such as `x=push; git $x` against `Bash(git push:*)`).
func (b bashSpec) covers(cmd shellCmd, deny bool) bool {
	if b.matchesText(cmd.text(), deny) {
		return true
	}
	return deny && cmd.hasDynamic() && b.mayMatch(cmd.words)
}

func globStringMatch(pat, s string) bool {
	return globMatch(pat, s, false)
}

// globMatch reports whether s matches pat, in which "*" is any text. With
// emptyInner, a "*" with a space on both sides matches no word too, so
// "a * b" also matches "a b".
func globMatch(pat, s string, emptyInner bool) bool {
	parts := strings.Split(pat, "*")
	var re strings.Builder
	re.WriteString("(?s)^")
	for i, part := range parts {
		if i == len(parts)-1 {
			re.WriteString(regexp.QuoteMeta(part))
			break
		}
		if before, ok := strings.CutSuffix(part, " "); ok && emptyInner && strings.HasPrefix(parts[i+1], " ") {
			re.WriteString(regexp.QuoteMeta(before) + "( .*)?")
			continue
		}
		re.WriteString(regexp.QuoteMeta(part) + ".*")
	}
	re.WriteString("$")
	compiled, err := regexp.Compile(re.String())
	return err == nil && compiled.MatchString(s)
}

// wordsMayMatch reports whether cmdWords could expand at runtime into a word
// sequence matching pat (as a prefix when prefix is true, or exactly otherwise).
func wordsMayMatch(pat []string, prefix bool, cmdWords []shellWord) bool {
	if len(pat) == 0 {
		return prefix || len(cmdWords) == 0
	}
	cur := make([]bool, len(pat)+1)
	cur[0] = true
	skipStars(pat, cur)
	for _, w := range cmdWords {
		next := make([]bool, len(pat)+1)
		for j := range cur {
			if cur[j] {
				stepWord(pat, prefix, j, w, next)
			}
		}
		skipStars(pat, next)
		cur = next
		if prefix && cur[len(pat)] {
			return true
		}
	}
	return cur[len(pat)]
}

// stepWord marks in next the states the command word w leads to from state
// j: the first j words of pat are matched.
func stepWord(pat []string, prefix bool, j int, w shellWord, next []bool) {
	switch {
	case j == len(pat):
		if prefix || w.splittable {
			next[len(pat)] = true
		}
	case !w.dynamic:
		if pat[j] == "*" {
			// A standalone "*" in a rule can span multiple words.
			next[j] = true
			next[j+1] = true
		} else if globStringMatch(pat[j], w.text) {
			next[j+1] = true
		}
	case !w.splittable:
		// Quoted dynamic word expands to exactly one word.
		if pat[j] == "*" {
			next[j] = true
		}
		next[j+1] = true
	default:
		// Unquoted expansion/glob/brace (or "$@") can expand to 0, 1, or more words.
		for k := j; k <= len(pat); k++ {
			next[k] = true
		}
	}
}

// skipStars marks the states reachable from the ones in reach without using
// up a command word: a standalone "*" in a rule also matches no words, so
// `git "$x"` cannot slip a push past `git * push`.
func skipStars(pat []string, reach []bool) {
	for j, p := range pat {
		if reach[j] && p == "*" {
			reach[j+1] = true
		}
	}
}

// globWordsMayMatch reports whether cmdWords could expand into a command string
// matching a glob specifier.
func globWordsMayMatch(spec string, cmdWords []shellWord) bool {
	if !anyDynamic(cmdWords) {
		return globStringMatch(spec, joinWords(cmdWords))
	}
	lits := strings.Split(spec, "*")
	first, last := lits[0], lits[len(lits)-1]

	var preWords []shellWord
	for _, w := range cmdWords {
		if w.dynamic {
			break
		}
		preWords = append(preWords, w)
	}
	if pre := joinWords(preWords); pre != "" && first != "" {
		if !strings.HasPrefix(pre, first) && !strings.HasPrefix(first, pre+" ") {
			return false
		}
	}

	var sufWords []shellWord
	for i := len(cmdWords) - 1; i >= 0; i-- {
		if cmdWords[i].dynamic {
			break
		}
		sufWords = append([]shellWord{cmdWords[i]}, sufWords...)
	}
	if suf := joinWords(sufWords); suf != "" && last != "" {
		if !strings.HasSuffix(suf, last) && !strings.HasSuffix(last, " "+suf) {
			return false
		}
	}
	return true
}
