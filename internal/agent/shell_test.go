package agent

import (
	"reflect"
	"testing"
)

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

func TestParseShell(t *testing.T) {
	cases := []struct {
		name string
		line string
		want []string
	}{
		{"one", "go test ./...", []string{"go test ./..."}},
		{"chain", "a && b || c; d | e & f", []string{"a", "b", "c", "d", "e", "f"}},
		{"quotes", `git commit -m "a && b" -m 'c; d'`, []string{"git commit -m a && b -m c; d"}},
		{"substitution", "echo $(git rev-parse HEAD)", []string{"git rev-parse HEAD", "echo $(…)"}},
		{"nested", "echo $(echo $(id))", []string{"id", "echo $(…)", "echo $(…)"}},
		{"git options", "git -C /x -c a=b --no-pager log -1", []string{"git log -1"}},
		{"wrappers", "FOO=1 env BAR=2 /bin/ls -la", []string{"ls -la"}},
		{"fd redirect", "go vet ./... 2>&1 | tail -5", []string{"go vet ./...", "tail -5"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseShell(c.line).texts(); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("parseShell(%q) = %q, want %q", c.line, got, c.want)
			}
		})
	}
}

func TestParseShellScript(t *testing.T) {
	cases := []struct {
		name   string
		line   string
		want   []string
		opaque bool
	}{
		{"-c", "bash -c 'git push'", []string{"git push", "bash -c git push"}, false},
		{"-c --", "bash -c -- 'git push'", []string{"git push", "bash -c -- git push"}, false},
		{"-c -", "bash -c - 'git push'", []string{"git push", "bash -c - git push"}, false},
		{"option after -c", "bash -c -e 'git push'", []string{"git push", "bash -c -e git push"}, false},
		{"option before -c", "sh -e -c 'git push'", []string{"git push", "sh -e -c git push"}, false},
		{"-o before -c", "bash -o pipefail -c 'git push'", []string{"git push", "bash -o pipefail -c git push"}, false},
		{"-o after -c", "bash -c -o pipefail 'git push'", []string{"git push", "bash -c -o pipefail git push"}, false},
		{"+o after -c", "bash -c +o errexit 'git push'", []string{"git push", "bash -c +o errexit git push"}, false},
		{"combined flags", "sh -ec 'git push'", []string{"git push", "sh -ec git push"}, false},
		{"long option", "bash --norc -c 'git push'", []string{"git push", "bash --norc -c git push"}, false},
		{"no script after --", "bash -c --", []string{"bash -c --"}, true},
		{"no script after options", "bash -c -e", []string{"bash -c -e"}, true},
		{"no script", "bash -c", []string{"bash -c"}, true},
		{"script file after --", "bash -- scripts/check.sh", []string{"bash -- scripts/check.sh"}, false},
		{"stdin", "bash", []string{"bash"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseShell(c.line)
			if !reflect.DeepEqual(got.texts(), c.want) || got.opaque != c.opaque {
				t.Fatalf("parseShell(%q) = %q, opaque %v; want %q, opaque %v", c.line, got.texts(), got.opaque, c.want, c.opaque)
			}
		})
	}
}

func TestParseShellBypasses(t *testing.T) {
	cases := []struct {
		name   string
		line   string
		opaque bool
	}{
		// Required bypass cases (factory-by6, factory-ta8, dynamic command/subcommand).
		{"bash -s with operand", "echo 'git push' | bash -s foo", true},
		{"bash -co flag group", "bash -co pipefail 'git push'", false},
		{"bash -eo flag group before -c", "bash -eo pipefail -c 'git push'", false},
		{"zsh --emulate before -c", "zsh --emulate sh -c 'git push'", false},
		{"dynamic git subcommand", "x=push; git $x", false},
		{"dynamic command substitution", "$(echo git) push", true},

		// Additional shell option & invocation bypasses.
		{"bash -es with operand", "echo 'git push' | bash -es foo", true},
		{"bash -s -- with operand", "echo 'git push' | bash -s -- foo", true},
		{"zsh -s with operand", "echo 'git push' | zsh -s foo", true},
		{"sh -s with operand", "echo 'git push' | sh -s foo", true},
		{"bash -oc flag group", "bash -oc pipefail 'git push'", false},
		{"bash -cO flag group", "bash -cO extglob 'git push'", false},
		{"bash -oO multiple value flags", "bash -oO pipefail extglob -c 'git push'", false},
		{"bash +O before -c", "bash +O extglob -c 'git push'", false},
		{"zsh -co flag group", "zsh -co pipefail 'git push'", false},
		{"zsh -opipefail attached option", "zsh -opipefail -c 'git push'", false},
		{"zsh -onoclobber with c in option name", "zsh -onoclobber -c 'git push'", false},
		{"zsh -bc ends options", "zsh -bc 'git push'", false},
		{"zsh -c- stacked dash", "zsh -c- 'git push'", false},
		{"bash --rcfile stdin", "bash --rcfile /dev/stdin -i scripts/check.sh", true},
		{"bash -c dynamic script", `bash -c "$cmd"`, true},
		{"bash dynamic script file", `bash "$script"`, true},
		{"tcsh -c", "tcsh -c 'git push'", false},
		{"csh -c", "csh -c 'git push'", false},
		{"tcsh stdin", "echo 'git push' | tcsh", true},
		{"fish -C init command", "fish -C 'git push' -c 'echo ok'", false},
		{"fish --init-command=", "fish --init-command='git push' -c 'echo ok'", false},
		{"source stdin", "source /dev/stdin", true},
		{"dot process substitution", ". <(echo git push)", true},
		{"source dynamic", `source "$f"`, true},

		// Dynamic command names, expansions, globs, braces, ANSI-C quoting.
		{"dynamic variable command", "cmd=git; $cmd push", true},
		{"partial dynamic command", "g${x}t push", true},
		{"backquote command", "`echo git` push", true},
		{"glob question mark command", "/usr/bin/g?t push", true},
		{"glob bracket command", "/usr/bin/gi[t] push", true},
		{"glob mixed quote bracket command", `/usr/bin/gi["t"] push`, true},
		{"extglob command", "/usr/bin/@(git) push", true},
		{"brace expansion command", "{git,push}", true},
		{"quoted dynamic git subcommand", `x=push; git "$x"`, false},
		{"partial dynamic git subcommand", "x=sh; git pu$x", false},
		{"command subst git subcommand", "git $(echo push)", false},
		{"brace expansion git subcommand", "git {push,status}", false},
		{"glob git subcommand", "git p*", false},
		{"unquoted git -C value", "git -C $dir status", false},
		{"dynamic git flag", "git -$x /tmp push", false},
		{"quoted $@ git subcommand", `set -- push; git "$@"`, false},
		{"quoted array expansion gh", `a=(pr merge); gh "${a[@]}" 3`, false},
		{"dynamic gh subcommand", "x=merge; gh pr $x 3", false},
		{"unquoted gh subcommand", `x="pr merge"; gh $x 3`, false},
		{"ansi-c hex git push", `git $'\x70\x75\x73\x68'`, false},
		{"ansi-c hex command", `$'\x67\x69\x74' push`, false},
		{"ansi-c octal git push", `git $'\160ush'`, false},
		{"locale quote git push", `git $"push"`, false},
		{"locale quote command", `$"git" push`, true},
		{"mixed quotes and backslash", `git "p"'u'\sh`, false},
		{"line continuation", "g\\\nit p\\\nush", false},
		{"git -c alias", "git -c alias.p=push p", true},
		{"git -calias inline", "git -calias.p=push p", true},
		{"git --config-env alias", "git --config-env alias.p=V p", true},
		{"git --attr-source", "git --attr-source HEAD push", false},

		// Wrapper bypasses.
		{"env -S split with trailing arg", "env -S 'git' push", false},
		{"env -S inline with trailing arg", "env -S'-u HOME git' push", false},
		{"env -S backslash escape", `env -S 'git\_push'`, true},
		{"env -S dynamic", `env -S "$cmd"`, true},
		{"env -iS cluster", "env -iS 'git push'", false},
		{"env -P altpath", "env -P /usr/bin git push", false},
		{"env splittable assignment", "env FOO=$x", true},
		{"xargs appends subcommand", "echo push | xargs git", false},
		{"xargs into env", "echo 'git push' | xargs env", true},
		{"xargs -I into sh -c", "echo 'git push' | xargs -I{} sh -c '{}'", true},
		{"xargs -I into git", "echo push | xargs -I{} git {}", false},
		{"xargs -0n cluster", "echo origin | xargs -0n 1 git push", false},
		{"xargs -da attached delimiter", "echo origin | xargs -da git push", false},
		{"eval dynamic", `eval "$cmd"`, true},
		{"eval after --", "eval -- 'git push'", false},

		// Substitutions in compound commands, expressions, heredocs, depth & parse errors.
		{"param default substitution", `echo "${x:-$(git push)}"`, false},
		{"arithm exp substitution", "echo $(( $(git push) ))", false},
		{"arithm cmd substitution", "(( $(git push) ))", false},
		{"test clause substitution", "[[ $(git push) == x ]]", false},
		{"let substitution", `let "a=$(git push)"`, false},
		{"export substitution", "export X=$(git push)", false},
		{"for items substitution", `for x in $(git push); do echo "$x"; done`, false},
		{"c-style for substitution", "for ((i=$(git push); i<1; i++)); do :; done", false},
		{"case word substitution", "case $(git push) in *) : ;; esac", false},
		{"case pattern substitution", "case x in $(git push)) : ;; esac", false},
		{"time keyword", "time git push", false},
		{"coproc keyword", "coproc git push", false},
		{"function declaration", "f() { git push; }; f", false},
		{"here-string substitution", `cat <<< "$(git push)"`, false},
		{"heredoc param default substitution", "cat <<EOF\n${x:-$(git push)}\nEOF", false},
		{"deep substitution nesting", "echo $(echo $(echo $(echo $(echo $(echo $(echo $(echo $(echo $(git push)))))))))", true},
		{"deep eval nesting", "eval eval eval eval eval eval eval eval eval eval git push", true},
		{"zsh anonymous function parse error", "() { git push; }", true},
		{"truncated syntax parse error", "git status &&", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseShell(c.line)
			if got.opaque != c.opaque {
				t.Errorf("parseShell(%q).opaque = %v, want %v (commands: %q)", c.line, got.opaque, c.opaque, got.texts())
			}
			if ok, why := shellPolicy.Judge(run(c.line)); ok {
				t.Fatalf("shellPolicy.Judge(%q) allowed, want refused (commands: %q, opaque: %v)", c.line, got.texts(), got.opaque)
			} else if why == "" {
				t.Fatal("a refusal must say why")
			}
		})
	}
}

func TestParseShellAllowedAndConfined(t *testing.T) {
	allowed := []struct {
		name string
		line string
	}{
		{"git commit with quoted var", `git commit -m "$msg"`},
		{"git -C quoted var", `git -C "$dir" status`},
		{"git -c user.name quoted var", `git -c user.name="$name" commit -m "hi"`},
		{"git log quoted ref", `git log "$ref"`},
		{"git add glob", "git add *.go"},
		{"git add braces", "git add {a,b}.go"},
		{"bracket test builtin", `if [ -z "$x" ]; then git status; fi`},
		{"for loop over glob", `for f in *.go; do gofmt -w "$f"; done`},
		{"echo env var and go test", `echo "$HOME" && go test "$pkg"`},
		{"xargs gofmt", "find . -name '*.go' | xargs gofmt -l"},
		{"xargs -I gofmt", "find . -name '*.go' | xargs -I{} gofmt -l {}"},
		{"gh pr view var", `gh pr view "$n"`},
		{"gh issue list var", `gh issue list --label "$l"`},
		{"gh quoted single var with safe subcommand", `gh "$x" list`},
		{"env -u quoted var", `env -u "$var" git status`},
		{"env quoted assign", `env FOO="$val" git status`},
		{"env -S safe command", "env -S 'git' status"},
		{"export and git status", "export FOO=1 && git status"},
		{"bash -co safe command", "bash -co pipefail 'git status'"},
		{"bash -eo -c safe command", "bash -eo pipefail -c 'git status'"},
		{"zsh --emulate -c safe command", "zsh --emulate sh -c 'git status'"},
		{"empty heredoc", "cat <<EOF\nEOF"},
		{"comment only", "# just a comment"},
	}
	for _, c := range allowed {
		t.Run("allow/"+c.name, func(t *testing.T) {
			if ok, why := shellPolicy.Judge(run(c.line)); !ok {
				t.Fatalf("shellPolicy.Judge(%q) refused (%s), want allowed", c.line, why)
			}
		})
	}

	confinedRefused := []struct {
		name   string
		policy Policy
		line   string
	}{
		{"block redirect writes", ownerPolicy, "{ git log; } > /tmp/x"},
		{"subshell redirect writes", ownerPolicy, "(git log) > /tmp/x"},
		{"read-write redirect", ownerPolicy, "git log <> /tmp/x"},
		{"clobber redirect", ownerPolicy, "git log >| /tmp/x"},
		{"append-all redirect", ownerPolicy, "git log &>> /tmp/x"},
		{"dynamic redirect target", ownerPolicy, `git log > "$f"`},
		{"dynamic dup target", ownerPolicy, "git log >&$fd"},
		{"comment only without a shell", readPolicy, "# just a comment"},
		{"comment only in owner", ownerPolicy, "# just a comment"},
		{"bare time in owner", ownerPolicy, "git log && time"},
		{"test clause in owner", ownerPolicy, "[[ -f go.mod ]]"},
		{"arithm cmd in owner", ownerPolicy, "(( 1 + 1 ))"},
		{"export in owner", ownerPolicy, "export FOO=1"},
	}
	for _, c := range confinedRefused {
		t.Run("confined/"+c.name, func(t *testing.T) {
			if ok, why := c.policy.Judge(run(c.line)); ok {
				t.Fatalf("Judge(%q) allowed, want refused", c.line)
			} else if why == "" {
				t.Fatal("a refusal must say why")
			}
		})
	}
}

func TestDenyDynamicGlobAndExact(t *testing.T) {
	p := Policy{
		Dir:   "/w",
		Tools: []string{"Bash"},
		Allow: []string{"Bash"},
		Deny:  []string{"Bash(npm run *:test)", "Bash(git push)", "Bash(git * push:*)"},
	}
	cases := []struct {
		name  string
		line  string
		allow bool
	}{
		{"glob matches dynamic arg", "npm run $x", false},
		{"glob skips unrelated command", "echo $x", true},
		{"glob skips wrong subcommand", "npm install $x", true},
		{"glob skips wrong static suffix", "npm run $x foo", true},
		{"exact matches dynamic arg", "git $x", false},
		{"exact allows unrelated static", "git status", true},
		{"middle wildcard matches quoted dynamics", `git "$a" "$b" push`, false},
		{"middle wildcard matches a static word", "git foo push", false},
		{"middle wildcard matches static words and arguments", "git foo bar push origin main", false},
		{"middle wildcard needs the whole word", "git foo pushx", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if ok, why := p.Judge(run(c.line)); ok != c.allow {
				t.Fatalf("Judge(%q) = %v (%s), want %v", c.line, ok, why, c.allow)
			}
		})
	}
}
