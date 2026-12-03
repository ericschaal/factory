package agent

import (
	"path/filepath"
	"regexp"
	"strings"
)

// shellInfo is what a policy needs to know about a command line: every
// command it would run, as Claude Code's rules see a command, and whether
// it redirects output to a file, substitutes a command's output, or runs a
// script it cannot read (a shell reading its standard input).
type shellInfo struct {
	commands    []string
	writes      bool
	substitutes bool
	opaque      bool
}

// maxShellDepth bounds nested substitutions and shell -c scripts; deeper
// ones are kept whole, so no allow rule matches them.
const maxShellDepth = 8

// parseShell splits a command line into its commands: at ;, &, &&, |, ||,
// newlines and parentheses outside quotes, and inside $(…), `…`, <(…),
// sh -c and eval. Each command is normalized so a prefix rule sees what
// runs: leading variable assignments and wrappers such as env, command and
// xargs dropped, the program's directory dropped, and git's global options
// dropped. It is not a shell: anything it cannot read stays in a command
// no allow rule names.
func parseShell(line string) shellInfo {
	var sh shellInfo
	sh.parse(line, 0)
	return sh
}

const substituted = "$(…)"

func (sh *shellInfo) parse(line string, depth int) {
	if depth > maxShellDepth {
		sh.commands = append(sh.commands, line)
		return
	}
	var (
		words    []string
		w        strings.Builder
		inWord   bool
		quoted   bool      // the word so far has quoting in it
		redirect bool      // the command so far has a redirection
		pending  byte      // 'o' output target, 'i' input, 'h' heredoc delimiter
		heredocs []heredoc // heredocs whose bodies start at the next newline
	)
	endWord := func() {
		if !inWord {
			return
		}
		word := w.String()
		w.Reset()
		inWord = false
		wasQuoted := quoted
		quoted = false
		if pending != 0 {
			redirect = true
		}
		switch pending {
		case 'o':
			if word != "/dev/null" && word != "/dev/stdout" && word != "/dev/stderr" {
				sh.writes = true
			}
		case 'h':
			heredocs = append(heredocs, heredoc{delim: word, quoted: wasQuoted})
		case 'i':
		default:
			words = append(words, word)
		}
		pending = 0
	}
	endCmd := func() {
		endWord()
		sh.add(words, depth, redirect)
		words, redirect = nil, false
	}
	sub := func(inner string) {
		sh.substitutes = true
		sh.parse(inner, depth+1)
		w.WriteString(substituted)
		inWord = true
	}
	// fd drops a file descriptor number written just before a redirection.
	fd := func() {
		if inWord && allDigits(w.String()) {
			w.Reset()
			inWord = false
		}
		endWord()
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		next := byte(0)
		if i+1 < len(line) {
			next = line[i+1]
		}
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '\n':
			endCmd()
			for _, h := range heredocs {
				end := heredocEnd(line, i, h.delim)
				if !h.quoted {
					// bash substitutes in the body of an unquoted heredoc.
					sh.substitutions(line[min(i+1, end):end], depth)
				}
				i = end
			}
			heredocs = nil
		case c == '#' && !inWord:
			for i < len(line) && line[i] != '\n' {
				i++
			}
			i--
		case c == '\\':
			if next != '\n' && next != 0 {
				w.WriteByte(next)
				inWord, quoted = true, true
			}
			i++
		case c == '\'':
			quoted = true
			j := strings.IndexByte(line[i+1:], '\'')
			if j < 0 {
				j = len(line) - i - 1
			}
			w.WriteString(line[i+1 : i+1+j])
			inWord = true
			i += j + 1
		case c == '"':
			inWord, quoted = true, true
			for i++; i < len(line) && line[i] != '"'; i++ {
				switch {
				case line[i] == '\\' && i+1 < len(line):
					if strings.IndexByte("$`\"\\\n", line[i+1]) < 0 {
						w.WriteByte('\\')
					}
					i++
					w.WriteByte(line[i])
				case line[i] == '$' && i+1 < len(line) && line[i+1] == '(':
					end := closeParen(line, i+1)
					sub(line[i+2 : end])
					i = end
				case line[i] == '`':
					end := closeTick(line, i)
					sub(line[i+1 : end])
					i = end
				default:
					w.WriteByte(line[i])
				}
			}
		case c == '`':
			end := closeTick(line, i)
			sub(line[i+1 : end])
			i = end
		case c == '$' && next == '(', (c == '<' || c == '>') && next == '(':
			end := closeParen(line, i+1)
			sub(line[i+2 : end])
			i = end
		case c == '>':
			fd()
			j := i + 1
			if j < len(line) && line[j] == '>' {
				j++
			}
			if j < len(line) && line[j] == '|' {
				j++
			}
			if j < len(line) && line[j] == '&' {
				j = dupTarget(line, j+1, &pending)
			} else {
				pending = 'o'
			}
			i = j - 1
		case c == '<':
			fd()
			switch {
			case next == '&':
				i = dupTarget(line, i+2, &pending) - 1
			case strings.HasPrefix(line[i:], "<<<"):
				pending = 'i'
				i += 2
			case next == '<':
				pending = 'h'
				i++
				if i+1 < len(line) && line[i+1] == '-' {
					i++
				}
			default:
				pending = 'i'
			}
		case c == '&' && next == '>':
			endWord()
			pending = 'o'
			i++
			if i+1 < len(line) && line[i+1] == '>' {
				i++
			}
		case c == '&' || c == '|' || c == ';' || c == '(' || c == ')':
			endCmd()
			if (c == '&' || c == '|' || c == ';') && (next == c || c == '|' && next == '&') {
				i++
			}
		default:
			w.WriteByte(c)
			inWord = true
		}
	}
	endCmd()
}

// heredoc is a heredoc's delimiter word. A quoted one ('EOF', "EOF", \EOF)
// makes the body plain text.
type heredoc struct {
	delim  string
	quoted bool
}

// dupTarget reads what follows >& or <& at j: a file descriptor or "-"
// duplicates or closes one, and is skipped; anything else is a file, which
// pending marks as the next word's role. It returns where to go on.
func dupTarget(line string, j int, pending *byte) int {
	k := j
	for k < len(line) && (line[k] == ' ' || line[k] == '\t') {
		k++
	}
	end := k
	for end < len(line) && strings.IndexByte(" \t\n;&|<>()", line[end]) < 0 {
		end++
	}
	if word := line[k:end]; word == "-" || allDigits(word) {
		return end
	}
	*pending = 'o'
	return j
}

// substitutions records the commands substituted in text that is like a
// double-quoted string: a heredoc's body.
func (sh *shellInfo) substitutions(text string, depth int) {
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '\\':
			i++
		case text[i] == '`':
			end := closeTick(text, i)
			sh.substitutes = true
			sh.parse(text[i+1:end], depth+1)
			i = end
		case (text[i] == '$' || text[i] == '<' || text[i] == '>') && i+1 < len(text) && text[i+1] == '(':
			end := closeParen(text, i+1)
			sh.substitutes = true
			sh.parse(text[i+2:end], depth+1)
			i = end
		}
	}
}

// heredocEnd returns the index of the newline that ends a heredoc's body,
// which starts after the newline at i, or the end of line.
func heredocEnd(line string, i int, delim string) int {
	for i < len(line) {
		j := strings.IndexByte(line[i+1:], '\n')
		if j < 0 {
			return len(line)
		}
		end := i + 1 + j
		if strings.TrimLeft(line[i+1:end], "\t") == delim {
			return end
		}
		i = end
	}
	return i
}

// closeParen returns the index of the parenthesis closing the one at open,
// or the end of line.
func closeParen(line string, open int) int {
	depth := 0
	for i := open; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '\'':
			if j := strings.IndexByte(line[i+1:], '\''); j >= 0 {
				i += j + 1
			}
		case '"':
			i = closeQuote(line, i)
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(line)
}

// closeQuote returns the index of the double quote closing the one at open,
// past any $(…) or `…` inside, or the end of line.
func closeQuote(line string, open int) int {
	for i := open + 1; i < len(line); i++ {
		switch {
		case line[i] == '\\':
			i++
		case line[i] == '$' && i+1 < len(line) && line[i+1] == '(':
			i = closeParen(line, i+1)
		case line[i] == '`':
			i = closeTick(line, i)
		case line[i] == '"':
			return i
		}
	}
	return len(line)
}

// closeTick returns the index of the backquote closing the one at open, or
// the end of line.
func closeTick(line string, open int) int {
	for i := open + 1; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '`':
			return i
		}
	}
	return len(line)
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
	"env": set("-u", "--unset", "-C", "--chdir", "-S", "--split-string"), "command": nil, "builtin": nil,
	"exec": set("-a"), "nohup": nil, "time": set("-f", "-o"),
	"sudo": set("-u", "-g", "-h", "-C", "-p", "-U", "-D", "-r", "-t"), "doas": set("-u", "-C"),
	"xargs": set("-n", "-I", "-L", "-P", "-d", "-s", "-E", "-a"), "timeout": set("-s", "--signal", "-k", "--kill-after"),
	"nice": set("-n"), "ionice": set("-c", "-n", "-p"), "stdbuf": set("-i", "-o", "-e"),
}

var shells = set("sh", "bash", "zsh", "dash", "ksh")

// shellValueOptions are a shell's options that take the next word.
var shellValueOptions = set("-o", "+o", "-O", "+O", "--rcfile", "--init-file")

// gitValueOptions are git's global options that take the next word.
var gitValueOptions = map[string]bool{"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
	"--namespace": true, "--exec-path": true, "--config-env": true, "--super-prefix": true}

// add normalizes one command's words and records it, with the scripts it
// runs through a shell or eval. A command that runs no program but still
// does something (a redirection, an assignment, a bare wrapper) is recorded
// as the empty command, so a rule judges it too; only shell keywords alone
// are nothing.
func (sh *shellInfo) add(words []string, depth int, redirect bool) {
	acts := redirect
	for len(words) > 0 {
		switch first := words[0]; {
		case first == "{" || first == "}" || first == "!" || first == "if" || first == "then" ||
			first == "else" || first == "elif" || first == "do" || first == "while" || first == "until" ||
			first == "fi" || first == "done" || first == "esac":
			words = words[1:]
		case assignRE.MatchString(first):
			words, acts = words[1:], true
		case isWrapper(filepath.Base(first)):
			acts = true
			name := filepath.Base(first)
			words = words[1:]
			for len(words) > 0 && (strings.HasPrefix(words[0], "-") || assignRE.MatchString(words[0])) {
				if !wrappers[name][words[0]] || len(words) < 2 {
					words = words[1:]
					continue
				}
				if name == "env" && (words[0] == "-S" || words[0] == "--split-string") {
					sh.parse(words[1], depth+1) // env runs the split string
				}
				words = words[2:]
			}
			if name == "timeout" && len(words) > 0 {
				words = words[1:] // the duration
			}
		default:
			goto normalized
		}
	}
	if acts {
		sh.commands = append(sh.commands, "")
	}
	return
normalized:
	if strings.Contains(words[0], "/") {
		words = append([]string{filepath.Base(words[0])}, words[1:]...)
	}
	switch words[0] {
	case "eval":
		sh.parse(strings.Join(words[1:], " "), depth+1)
	case "git":
		rest := words[1:]
		for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
			n := 1
			if gitValueOptions[rest[0]] {
				n = 2
			}
			rest = rest[min(n, len(rest)):]
		}
		words = append([]string{"git"}, rest...)
	default:
		if shells[words[0]] {
			opaque := true // until a -c script or a script file shows what it runs
			// Options come first, wherever -c is among them; the first
			// operand after them, or after - or --, is what the shell runs.
			command := false
			i := 1
			for ; i < len(words); i++ {
				a := words[i]
				if a == "--" || a == "-" {
					i++
					break
				}
				if shellValueOptions[a] {
					i++
					continue
				}
				if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
					break
				}
				if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
					command = true
				}
			}
			if i < len(words) {
				if a := words[i]; command {
					sh.parse(a, depth+1)
					opaque = false
				} else {
					// A script file the command names, unless it is the
					// shell's input or a substitution's output.
					opaque = a == "/dev/stdin" || strings.HasPrefix(a, "/dev/fd/") || strings.Contains(a, substituted)
				}
			}
			// Only ever set: a later command must not clear an earlier one's.
			sh.opaque = sh.opaque || opaque
		}
	}
	sh.commands = append(sh.commands, strings.Join(words, " "))
}

func isWrapper(name string) bool {
	_, ok := wrappers[name]
	return ok
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return s != ""
}
