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
		pending  byte     // 'o' output target, 'i' input, 'h' heredoc delimiter
		heredocs []string // delimiters whose bodies start at the next newline
	)
	endWord := func() {
		if !inWord {
			return
		}
		word := w.String()
		w.Reset()
		inWord = false
		switch pending {
		case 'o':
			if word != "/dev/null" && word != "/dev/stdout" && word != "/dev/stderr" {
				sh.writes = true
			}
		case 'h':
			heredocs = append(heredocs, strings.Trim(word, `'"`))
		case 'i':
		default:
			words = append(words, word)
		}
		pending = 0
	}
	endCmd := func() {
		endWord()
		sh.add(words, depth)
		words = nil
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
			for _, d := range heredocs {
				i = skipHeredoc(line, i, d)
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
				inWord = true
			}
			i++
		case c == '\'':
			j := strings.IndexByte(line[i+1:], '\'')
			if j < 0 {
				j = len(line) - i - 1
			}
			w.WriteString(line[i+1 : i+1+j])
			inWord = true
			i += j + 1
		case c == '"':
			inWord = true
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
				for j++; j < len(line) && (isDigit(line[j]) || line[j] == '-'); j++ {
				}
			} else {
				pending = 'o'
			}
			i = j - 1
		case c == '<':
			fd()
			switch {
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

// skipHeredoc returns the index of the newline that ends a heredoc's body,
// which starts after the newline at i, or the end of line.
func skipHeredoc(line string, i int, delim string) int {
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

// wrappers run the command that follows their options.
var wrappers = map[string]bool{"env": true, "command": true, "builtin": true, "exec": true, "nohup": true,
	"time": true, "sudo": true, "xargs": true, "timeout": true}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

// gitValueOptions are git's global options that take the next word.
var gitValueOptions = map[string]bool{"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
	"--namespace": true, "--exec-path": true, "--config-env": true, "--super-prefix": true}

// add normalizes one command's words and records it, with the scripts it
// runs through a shell or eval.
func (sh *shellInfo) add(words []string, depth int) {
	for len(words) > 0 {
		switch first := words[0]; {
		case first == "{" || first == "}" || first == "!" || first == "if" || first == "then" ||
			first == "else" || first == "elif" || first == "do" || first == "while" || first == "until" ||
			first == "fi" || first == "done" || first == "esac":
			words = words[1:]
		case assignRE.MatchString(first):
			words = words[1:]
		case wrappers[filepath.Base(first)]:
			words = words[1:]
			for len(words) > 0 && (strings.HasPrefix(words[0], "-") || assignRE.MatchString(words[0])) {
				words = words[1:]
			}
			if filepath.Base(first) == "timeout" && len(words) > 0 {
				words = words[1:] // the duration
			}
		default:
			goto normalized
		}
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
			sh.opaque = true // until a -c script or a script file shows what it runs
			for i, a := range words[1:] {
				if !strings.HasPrefix(a, "-") {
					sh.opaque = false // a script file: the command names it
					break
				}
				if !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && i+2 < len(words) {
					sh.parse(words[i+2], depth+1)
					sh.opaque = false
					break
				}
			}
		}
	}
	sh.commands = append(sh.commands, strings.Join(words, " "))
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
