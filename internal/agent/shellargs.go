package agent

import "strings"

// parseShellInvocation inspects a shell command (sh, bash, zsh, dash, ksh, ...)
// to parse its -c script or mark it opaque when it executes from stdin or a
// dynamic script/option.
func (sh *shellInfo) parseShellInvocation(words []shellWord, depth int) {
	s := shellArgs{sh: sh, depth: depth, shell: words[0].text, words: words, i: 1}
	if !s.options() {
		return
	}
	opaque := true // until a static -c script or a safe static script file shows what it runs
	if s.i < len(words) {
		w := words[s.i]
		switch {
		case s.command && !w.dynamic:
			sh.parse(w.text, depth+1)
			opaque = s.stdin
		case !s.command && !s.stdin:
			opaque = w.dynamic || isStdinPath(w.text)
		}
	}
	// Only ever set: a later command must not clear an earlier one's.
	sh.opaque = sh.opaque || opaque
}

// shellArgs scans a shell invocation's options; i is the word it is at.
type shellArgs struct {
	sh      *shellInfo
	depth   int
	shell   string
	words   []shellWord
	i       int
	command bool // -c: the first operand is the script
	stdin   bool // -s: the script is read from stdin
}

// options leaves i at the first operand, and reports false when it marked
// the command opaque instead.
func (s *shellArgs) options() bool {
	for ; s.i < len(s.words); s.i++ {
		switch s.option() {
		case optEnd:
			return true
		case optAbort:
			return false
		}
	}
	return true
}

// option scans the word at i, leaving i at the last word it consumed, or
// on optEnd at the first operand.
func (s *shellArgs) option() optStep {
	w := s.words[s.i]
	if w.dynamic {
		s.sh.opaque = true
		return optAbort
	}
	a := w.text
	if a == "--" || a == "-" || a == "+" || a == "+-" {
		s.i++
		return optEnd
	}
	if s.shell == "fish" {
		if step, ok := s.fishInitCommand(a); ok {
			return step
		}
	}
	if (s.shell == "ksh" || s.shell == "rksh") && a == "-R" {
		return s.skipValue()
	}
	if shellValueOptions[a] {
		if (a == "--rcfile" || a == "--init-file") && s.i+1 < len(s.words) {
			if val := s.words[s.i+1]; val.dynamic || isStdinPath(val.text) {
				s.sh.opaque = true
				return optAbort
			}
		}
		return s.skipValue()
	}
	if strings.HasPrefix(a, "--") || strings.HasPrefix(a, "+-") {
		return optNext
	}
	if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
		return optEnd
	}
	switch s.shell {
	case "zsh", "rzsh", "ksh", "rksh", "mksh":
		return s.zshCluster(a)
	}
	return s.bashCluster(a)
}

// skipValue steps over the word that the option at i takes as its value.
func (s *shellArgs) skipValue() optStep {
	if s.i+1 < len(s.words) && s.words[s.i+1].splittable {
		s.sh.opaque = true
		return optAbort
	}
	s.i++
	return optNext
}

// fishInitCommand parses the script of fish's -C / --init-command; ok is
// false when a is another option.
func (s *shellArgs) fishInitCommand(a string) (step optStep, ok bool) {
	if rest, ok := strings.CutPrefix(a, "--init-command="); ok {
		s.sh.parse(rest, s.depth+1)
		return optNext, true
	}
	if a != "-C" && a != "--init-command" {
		return optNext, false
	}
	if s.i+1 >= len(s.words) || s.words[s.i+1].dynamic {
		s.sh.opaque = true
		return optAbort, true
	}
	s.sh.parse(s.words[s.i+1].text, s.depth+1)
	s.i++
	return optNext, true
}

// zshCluster scans a short option cluster as zsh and ksh do.
func (s *shellArgs) zshCluster(a string) optStep {
	plus := a[0] == '+'
	endOpts := false
	for j := 1; j < len(a); j++ {
		switch a[j] {
		case 'o':
			if j == len(a)-1 && s.skipValue() == optAbort {
				return optAbort
			}
			// In zsh/ksh, characters after -o in the same word are the option name.
			j = len(a)
		case '-':
			// zsh stacked -- (e.g. -c-) ends options.
			endOpts = true
			j = len(a)
		case 'b':
			endOpts = endOpts || s.shell == "zsh" || s.shell == "rzsh"
		case 'c':
			s.command = s.command || !plus
		case 's':
			s.stdin = s.stdin || !plus
		}
	}
	if endOpts {
		s.i++
		return optEnd
	}
	return optNext
}

// bashCluster scans a short option cluster as bash, sh and dash do: letter
// by letter, consuming one following word per o or O.
func (s *shellArgs) bashCluster(a string) optStep {
	plus := a[0] == '+'
	valueArgs := 0
	for j := 1; j < len(a); j++ {
		switch a[j] {
		case 'o', 'O':
			valueArgs++
		case 'c':
			s.command = s.command || !plus
		case 's':
			s.stdin = s.stdin || !plus
		}
	}
	for range valueArgs {
		if s.skipValue() == optAbort {
			return optAbort
		}
	}
	return optNext
}
