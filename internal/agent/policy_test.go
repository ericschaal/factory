package agent

import (
	"path/filepath"
	"testing"
)

// ownerPolicy and sessionPolicy mirror the confined runs internal/dispatch
// starts; shellPolicy may run any command its deny rules do not name.
var (
	forbiddenRules = []string{"Bash(git push:*)", "Bash(gh pr merge:*)", "Bash(bd:*)"}
	shellPolicy    = Policy{Dir: "/w/wt", Tools: []string{"Read", "Edit", "Write", "Grep", "Glob", "Bash"},
		Allow: []string{"Read", "Edit", "Write", "Grep", "Glob", "Bash"},
		Deny:  forbiddenRules, Protect: []string{"/w/repo/.factory/runs/x.policy.json"}}
	readPolicy  = Policy{Dir: "/w/repo", Tools: []string{"Read", "Grep", "Glob"}, Allow: []string{"Read", "Grep", "Glob"}}
	ownerPolicy = Policy{Dir: "/w/repo", Tools: []string{"Read", "Grep", "Glob", "Bash"},
		Allow: []string{"Read", "Grep", "Glob", "Bash(bd show:*)", "Bash(bd list:*)", "Bash(git log:*)", "Bash(git status:*)",
			"Bash(factory beads apply --schema)"},
		Deny: []string{"Bash(bd comments add:*)"}}
	innerDenyPolicy  = Policy{Dir: "/w/wt", Tools: []string{"Bash"}, Allow: []string{"Bash"}, Deny: []string{"Bash(git * push:*)"}}
	pushDenyPolicy   = Policy{Dir: "/w/wt", Tools: []string{"Bash"}, Allow: []string{"Bash"}, Deny: []string{"Bash(git push:*)"}}
	innerAllowPolicy = Policy{Dir: "/w/wt", Tools: []string{"Bash"}, Allow: []string{"Bash(git * push:*)"}}
	globDenyPolicy   = Policy{Dir: "/w/wt", Tools: []string{"Bash"}, Allow: []string{"Bash"}, Deny: []string{"Bash(git * --force)"}}
	globAllowPolicy  = Policy{Dir: "/w/wt", Tools: []string{"Bash"}, Allow: []string{"Bash(git commit * --signoff)"}}
	sessionPolicy    = Policy{Dir: "/w/repo", Tools: []string{"Write", "Read", "Bash"},
		Allow: []string{"Edit(//w/plans/**)", "Read", "Bash(factory beads apply:*)"}}
)

func run(cmd string) ToolCall {
	return ToolCall{Name: "run_command", Args: map[string]any{"CommandLine": cmd}}
}

func file(tool, path string) ToolCall {
	return ToolCall{Name: tool, Args: map[string]any{"Path": path}}
}

func TestJudge(t *testing.T) {
	cases := []struct {
		name   string
		policy Policy
		call   ToolCall
		allow  bool
	}{
		// What each run does.
		{"shell runs tests", shellPolicy, run("go test ./..."), true},
		{"shell commits", shellPolicy, run("git add -A && git commit -m 'x'"), true},
		{"shell writes", shellPolicy, file("write_file", "/w/wt/a.go"), true},
		{"shell edits", shellPolicy, file("edit_file", "/w/wt/a.go"), true},
		{"shell manages its tasks", shellPolicy, ToolCall{Name: "manage_task", Args: map[string]any{}}, true},
		{"shell has no MCP tools", shellPolicy, ToolCall{Name: "call_mcp_tool", Args: map[string]any{}}, false},
		{"shell runs no browser code", shellPolicy, ToolCall{Name: "execute_browser_javascript", Args: map[string]any{}}, false},
		{"read-only runs no notebook", readPolicy, ToolCall{Name: "notebook_execution", Args: map[string]any{}}, false},
		{"read-only types into no process", readPolicy, ToolCall{Name: "send_command_input", Args: map[string]any{}}, false},
		{"read-only finishes", readPolicy, ToolCall{Name: "finish", Args: map[string]any{}}, true},
		{"owner manages its tasks", ownerPolicy, ToolCall{Name: "manage_task", Args: map[string]any{}}, true},
		{"shell has no web search it was not given", shellPolicy, ToolCall{Name: "search_web", Args: map[string]any{"query": "go"}}, false},
		{"finish always", ownerPolicy, ToolCall{Name: "finish", Args: map[string]any{"verdict": "merge"}}, true},
		{"read-only reads", readPolicy, file("read_file", "/w/repo/.factory/runs/x/brief.md"), true},
		{"read-only cannot write", readPolicy, file("write_file", "/w/wt/a.go"), false},
		{"read-only cannot edit", readPolicy, file("edit_file", "/w/wt/a.go"), false},
		{"read-only has no shell", readPolicy, run("ls"), false},
		{"read-only truncates no file", readPolicy, run("> go.mod"), false},
		{"read-only truncates no file after a command", readPolicy, run("true; > CLAUDE.md"), false},
		{"read-only assigns nothing", readPolicy, run("FOO=1"), false},
		{"owner truncates no file", ownerPolicy, run("git log; > go.mod"), false},
		{"owner runs no bare wrapper", ownerPolicy, run("git log && env"), false},
		{"owner keywords are nothing", ownerPolicy, run("if git log -1; then git status; fi"), true},
		{"read-only has no web search", readPolicy, ToolCall{Name: "search_web", Args: map[string]any{"query": "x"}}, false},
		{"read-only has no subagents", readPolicy, ToolCall{Name: "invoke_subagent", Args: map[string]any{"Prompt": "x"}}, false},
		{"owner lists beads", ownerPolicy, run("bd list --status open"), true},
		{"owner reads git log", ownerPolicy, run("git log --oneline -5 2>&1"), true},
		{"owner reads git log to null", ownerPolicy, run("git log > /dev/null"), true},
		{"owner exact rule", ownerPolicy, run("factory beads apply --schema"), true},
		{"owner exact rule with more", ownerPolicy, run("factory beads apply --schema plan.json"), false},
		{"owner cannot comment", ownerPolicy, run("bd comments add x hi"), false},
		{"owner cannot write", ownerPolicy, file("write_file", "/w/repo/a.go"), false},
		{"owner cannot run other commands", ownerPolicy, run("rm -rf /"), false},
		{"owner unknown tool", ownerPolicy, ToolCall{Name: "call_mcp_tool", Args: map[string]any{}}, false},
		{"owner web search", ownerPolicy, ToolCall{Name: "search_web", Args: map[string]any{"query": "x"}}, false},
		{"owner no path", ownerPolicy, ToolCall{Name: "read_file", Args: map[string]any{}}, false},
		{"owner no command", ownerPolicy, ToolCall{Name: "run_command", Args: map[string]any{}}, false},
		{"session writes its plan", sessionPolicy, file("write_file", "/w/plans/p.json"), true},
		{"session writes elsewhere", sessionPolicy, file("write_file", "/w/repo/p.json"), false},
		{"session escapes its plans", sessionPolicy, file("write_file", "/w/plans/../repo/p.json"), false},
		{"session applies", sessionPolicy, run("factory beads apply /w/plans/p.json"), true},
		{"session searches under Read", sessionPolicy, ToolCall{Name: "grep_search", Args: map[string]any{"SearchPath": "/w"}}, true},

		// Path rules whose glob doublestar cannot read, and directories with
		// glob metacharacters in their names.
		{"invalid glob in a deny rule denies", Policy{Dir: "/w", Allow: []string{"Read"}, Deny: []string{"Read(secrets[/**)"}}, file("read_file", "/w/a.go"), false},
		{"invalid glob in an allow rule does not allow", Policy{Dir: "/w", Allow: []string{"Read(secrets[/**)"}}, file("read_file", "/w/secrets[/a"), false},
		{"allow rule under a directory with metacharacters", Policy{Dir: "/w/p[1]{a}", Tools: []string{"Read"}, Allow: []string{"Read(**)"}, Deny: []string{"Read(.env)"}}, file("read_file", "/w/p[1]{a}/src/a.go"), true},
		{"deny rule under a directory with metacharacters", Policy{Dir: "/w/p[1]{a}", Allow: []string{"Read"}, Deny: []string{"Read(.env)"}}, file("read_file", "/w/p[1]{a}/.env"), false},

		// Hostile commands where every command but the denied may run.
		{"push", shellPolicy, run("git push origin HEAD"), false},
		{"push after and", shellPolicy, run("git status && git push"), false},
		{"push after semicolon", shellPolicy, run("git status;git push"), false},
		{"push after or", shellPolicy, run("false || git push"), false},
		{"push in background", shellPolicy, run("sleep 1 & git push"), false},
		{"push piped", shellPolicy, run("echo y | git push"), false},
		{"push on a new line", shellPolicy, run("git status\ngit push"), false},
		{"push in a subshell", shellPolicy, run("(cd .. && git push)"), false},
		{"push in braces", shellPolicy, run("{ git push; }"), false},
		{"push in if", shellPolicy, run("if true; then git push; fi"), false},
		{"push substituted", shellPolicy, run("echo $(git push)"), false},
		{"push substituted in quotes", shellPolicy, run(`echo "out: $(git push)"`), false},
		{"push in backquotes", shellPolicy, run("echo `git push`"), false},
		{"push in process substitution", shellPolicy, run("cat <(git push)"), false},
		{"push through bash -c", shellPolicy, run("bash -c 'git push'"), false},
		{"push through sh -lc", shellPolicy, run(`sh -lc "git push"`), false},
		{"push through eval", shellPolicy, run("eval git push"), false},
		{"push through quoted eval", shellPolicy, run(`eval "git status; git push"`), false},
		{"push piped into a shell", shellPolicy, run("echo 'git push' | sh"), false},
		{"push piped into a shell, then another shell", shellPolicy, run("echo 'git push' | sh; bash /dev/null"), false},
		{"push piped into a shell's stdin file", shellPolicy, run("echo 'git push' | bash /dev/stdin"), false},
		{"push piped into a shell's fd", shellPolicy, run("echo 'git push' | bash /dev/fd/0"), false},
		{"push piped into a shell's -", shellPolicy, run("echo 'git push' | bash -"), false},
		{"push from a process substitution", shellPolicy, run("bash <(echo git push)"), false},
		{"a script file", shellPolicy, run("bash scripts/check.sh"), true},
		{"push with an assignment", shellPolicy, run("GIT_TRACE=1 git push"), false},
		{"push through env", shellPolicy, run("env -i GIT_TRACE=1 git push"), false},
		{"push by path", shellPolicy, run("/usr/bin/git push"), false},
		{"push through command", shellPolicy, run("command git push"), false},
		{"push through nohup", shellPolicy, run("nohup git push &"), false},
		{"push through timeout", shellPolicy, run("timeout 10 git push"), false},
		{"push through xargs", shellPolicy, run("echo origin | xargs -n1 git push"), false},
		{"push with -C", shellPolicy, run("git -C /w/wt push"), false},
		{"push with -c", shellPolicy, run("git -c core.sshCommand=ssh push"), false},
		{"push with --no-pager", shellPolicy, run("git --no-pager push"), false},
		{"push with spaces", shellPolicy, run("git   push"), false},
		{"push with a tab", shellPolicy, run("git\tpush"), false},
		{"push with quotes", shellPolicy, run(`git "push"`), false},
		{"push with a backslash", shellPolicy, run(`git pu\sh`), false},
		{"push through bash -o", shellPolicy, run("bash -o pipefail -c 'git push'"), false},
		{"push through bash -c --", shellPolicy, run("bash -c -- 'git push'"), false},
		{"push through bash -c -e", shellPolicy, run("bash -c -e 'git push'"), false},
		{"push through sh -e -c", shellPolicy, run("sh -e -c 'git push'"), false},
		{"shell -c with no script", shellPolicy, run("bash -c --"), false},
		{"push through timeout -s", shellPolicy, run("timeout -s KILL 10 git push"), false},
		{"push through env -u", shellPolicy, run("env -u HOME git push"), false},
		{"push through env -S", shellPolicy, run("env -S 'git push'"), false},
		{"push through xargs -n", shellPolicy, run("echo origin | xargs -n 1 git push"), false},
		{"push through nice", shellPolicy, run("nice git push"), false},
		{"push through nice -n", shellPolicy, run("nice -n 5 git push"), false},
		{"push after a quoted paren", shellPolicy, run(`echo $(echo ")"; git push)`), false},
		{"push in an unquoted heredoc", shellPolicy, run("cat <<EOF\n$(git push origin HEAD)\nEOF"), false},
		{"push in backquotes in a heredoc", shellPolicy, run("cat <<EOF\n`git push`\nEOF"), false},
		{"push named in a quoted heredoc", shellPolicy, run("cat <<'EOF'\n$(git push)\nEOF"), true},
		{"bd anywhere", shellPolicy, run("go test ./... && bd close x"), false},
		{"merge a pr", shellPolicy, run("gh pr merge 3 --squash"), false},
		{"write the policy", shellPolicy, file("write_file", "/w/repo/.factory/runs/x.policy.json"), false},
		{"shell writes the policy", shellPolicy, run("echo '{}' > /w/repo/.factory/runs/x.policy.json"), false},
		{"push named in data", shellPolicy, run(`echo "git push" && git log --grep 'git push'`), true},
		{"push after a comment", shellPolicy, run("git status # && git push"), true},
		{"push in a heredoc body", shellPolicy, run("cat <<EOF\ngit push\nEOF\ngo test ./..."), true},
		{"push after a heredoc", shellPolicy, run("cat <<'EOF'\nhi\nEOF\ngit push"), false},
		{"git status", shellPolicy, run("git status"), true},
		{"git pushx is another command", shellPolicy, run("git pushx"), true},

		// Hostile commands against an allow list.
		{"owner chains a write", ownerPolicy, run("bd list && bd comments add x hi"), false},
		{"owner redirects to a file", ownerPolicy, run("git log > /tmp/x"), false},
		{"owner appends to a file", ownerPolicy, run("git log >> /tmp/x"), false},
		{"owner redirects all output", ownerPolicy, run("git log &> /tmp/x"), false},
		{"owner substitutes", ownerPolicy, run("git log $(rm -rf ~)"), false},
		{"owner pipes to a writer", ownerPolicy, run("git log | tee /tmp/x"), false},
		{"owner runs a shell", ownerPolicy, run("bash -c 'git log'"), false},
		{"owner substitutes in a heredoc", ownerPolicy, run("git log <<EOF\n$(rm -rf /tmp/y)\nEOF"), false},
		{"owner reads a quoted heredoc", ownerPolicy, run("git log <<'EOF'\nplain text\nEOF"), true},
		{"owner reads a double-quoted heredoc", ownerPolicy, run("git log <<\"EOF\"\n$(id)\nEOF"), true},
		{"owner duplicates to a file", ownerPolicy, run("git log >& /tmp/x"), false},
		{"owner duplicates to a file, no space", ownerPolicy, run("git log >&/tmp/x"), false},
		{"owner duplicates stderr", ownerPolicy, run("git log 2>&1"), true},
		{"owner closes stdout", ownerPolicy, run("git log >&-"), true},
		{"owner duplicates input", ownerPolicy, run("git log <&0"), true},
		{"owner hides behind an allowed prefix", ownerPolicy, run("git log; rm -rf ."), false},
		{"owner hides after a newline", ownerPolicy, run("git status\nrm -rf ."), false},

		// A newline inside a quoted argument against a glob rule.
		{"glob deny", globDenyPolicy, run("git push origin --force"), false},
		{"glob deny leaves other commands", globDenyPolicy, run("git push origin"), true},
		{"glob deny spans a newline in double quotes", globDenyPolicy, run("git push \"a\nb\" --force"), false},
		{"glob deny spans a newline in single quotes", globDenyPolicy, run("git push -m 'a\nb' --force"), false},
		{"glob deny spans a newline beside an expansion", globDenyPolicy, run("git push \"$x\" 'a\nb' --force"), false},
		{"glob allow", globAllowPolicy, run("git commit -m 'a b' --signoff"), true},
		{"glob allow spans a newline in single quotes", globAllowPolicy, run("git commit -m 'a\nb' --signoff"), true},
		{"glob allow spans a newline in double quotes", globAllowPolicy, run("git commit -m \"a\nb\" --signoff"), true},
		{"glob allow stops at an unquoted newline", globAllowPolicy, run("git commit -m a\nrm -rf . --signoff"), false},

		// A "*" between two words of a rule, against a command parseShell
		// shortened.
		{"inner * deny with a dropped git option", innerDenyPolicy, run("git -C dir push origin main"), false},
		{"inner * deny with no word between", innerDenyPolicy, run("git push origin main"), false},
		{"inner * deny with a word between", innerDenyPolicy, run("git foo push"), false},
		{"inner * deny behind a wrapper", innerDenyPolicy, run("env git push"), false},
		{"inner * deny keeps word boundaries", innerDenyPolicy, run("git pushx"), true},
		{"inner * deny leaves other commands", innerDenyPolicy, run("git status"), true},
		{"inner * deny catches an expansion", innerDenyPolicy, run("git $x"), false},
		{"inner * deny, quoted expansion as the subcommand", innerDenyPolicy, run(`x=push; git "$x"`), false},
		{"inner * deny, quoted expansion after a dropped git option", innerDenyPolicy, run(`x=push; git -C dir "$x"`), false},
		{"inner * deny, quoted expansion then arguments", innerDenyPolicy, run(`x=push; git "$x" origin main`), false},
		{"inner * deny, quoted expansion after another word", innerDenyPolicy, run(`git log "$x"`), false},
		{"inner * deny leaves another command's expansion", innerDenyPolicy, run(`x=push; echo "$x"`), true},
		{"prefix deny with a dropped git option", pushDenyPolicy, run("git -C dir push origin main"), false},
		{"prefix deny behind a wrapper", pushDenyPolicy, run("env git push"), false},
		{"inner * allow needs a word between", innerAllowPolicy, run("git push origin main"), false},
		{"inner * allow with a word between", innerAllowPolicy, run("git foo push origin main"), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ok, why := c.policy.Judge(c.call)
			if ok != c.allow {
				t.Fatalf("Judge(%v) = %v (%s), want %v", c.call, ok, why, c.allow)
			}
			if !ok && why == "" {
				t.Fatal("a refusal must say why")
			}
		})
	}
}

func TestBashSpecMatchesText(t *testing.T) {
	cases := []struct {
		spec, cmd string
		want      bool
	}{
		{"git push:*", "git push", true},
		{"git push:*", "git push origin", true},
		{"git push:*", "git pushx", false},
		{"git push *", "git push origin", true},
		{"factory beads apply --schema", "factory beads apply --schema", true},
		{"factory beads apply --schema", "factory beads apply --schema x", false},
		{"npm run *:test", "npm run unit:test", true},
		{"git * --force", "git push a\nb --force", true},
		{"git * push:*", "git foo push", true},
		{"git * push:*", "git -C dir push origin main", true},
		{"git * push *", "git foo push --force", true},
		{"git * push:*", "git foo pushx", false},
		{"git * push:*", "git push", false},
		{"git * push:*", "git status", false},
		{"git push:*", "git push", true},
		{"git push:*", "git push origin", true},
		{"git push:*", "git pushx", false},
		{"git push:*", "git * push", false},
	}
	for _, c := range cases {
		t.Run(c.spec+"/"+c.cmd, func(t *testing.T) {
			if got := parseBashSpec(c.spec).matchesText(c.cmd, false); got != c.want {
				t.Fatalf("parseBashSpec(%q).matchesText(%q, false) = %v, want %v", c.spec, c.cmd, got, c.want)
			}
		})
	}
}

func TestGlobMatchEmptyInner(t *testing.T) {
	cases := []struct {
		pat, s string
		want   bool
	}{
		{"git * push", "git push", true},
		{"git * push", "git foo bar push", true},
		{"git * push", "git pushx", false},
		{"git * push", "gitpush", false},
		{"git * push", "git xpush", false},
		{"git * * push", "git push", true},
		{"git * * push", "git a b push", true},
		{"rm * -rf *", "rm -rf /", true},
		{"rm * -rf *", "rm -rf", false},
		{"git push *", "git push", false},
		{"* push", "push", false},
		{"git*push", "gitpush", true},
		{"git *push", "git push", true},
		{"git *push", "gitpush", false},
		{"a.b * c", "a.b c", true},
		{"a.b * c", "axb c", false},
	}
	for _, c := range cases {
		t.Run(c.pat+"/"+c.s, func(t *testing.T) {
			if got := globMatch(c.pat, c.s, true); got != c.want {
				t.Fatalf("globMatch(%q, %q, true) = %v", c.pat, c.s, got)
			}
			if globMatch(c.pat, c.s, false) && !c.want {
				t.Fatalf("globMatch(%q, %q, false) matches what the wider match does not", c.pat, c.s)
			}
		})
	}
}

func TestProtectHomeSpellings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	hooks := filepath.Join(home, ".gemini", "config", "hooks.json")
	p := Policy{Dir: "/w", Allow: []string{"Bash", "Write"}, Protect: []string{hooks}}
	for _, cmd := range []string{"echo {} > " + hooks, "echo {} > ~/.gemini/config/hooks.json", "rm $HOME/.gemini/config/hooks.json"} {
		t.Run(cmd, func(t *testing.T) {
			if ok, _ := p.Judge(run(cmd)); ok {
				t.Fatalf("%q was allowed", cmd)
			}
		})
	}
	if ok, _ := p.Judge(file("write_file", hooks)); ok {
		t.Fatal("writing the hooks file was allowed")
	}
}

func TestLoadPolicy(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	writeFile(t, good, `{"dir":"/w","allow":["Read","Bash(git log:*)"]}`)
	if p, err := LoadPolicy(good); err != nil || p.Dir != "/w" || len(p.Allow) != 2 {
		t.Fatalf("LoadPolicy = %+v, %v", p, err)
	}
	for name, body := range map[string]string{"bad json": `{`, "bad rule": `{"deny":["Bash(git push"]}`} {
		t.Run(name, func(t *testing.T) {
			f := filepath.Join(dir, "bad.json")
			writeFile(t, f, body)
			if _, err := LoadPolicy(f); err == nil {
				t.Fatal("no error")
			}
		})
	}
}
