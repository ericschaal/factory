package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// The policies below mirror the runs internal/dispatch starts.
var (
	forbiddenRules = []string{"Bash(git push:*)", "Bash(gh pr create:*)", "Bash(gh pr comment:*)", "Bash(gh pr review:*)",
		"Bash(gh pr merge:*)", "Bash(gh pr close:*)", "Bash(gh pr edit:*)", "Bash(bd:*)"}
	implementPolicy = Policy{Dir: "/w/wt", Allow: []string{"Read", "Edit", "Write", "Grep", "Glob", "Bash"},
		Deny: forbiddenRules, Protect: []string{"/w/repo/.factory/runs/x.policy.json"}}
	reviewPolicy = Policy{Dir: "/w/wt", Allow: []string{"Read", "Grep", "Glob", "Bash"}, Deny: forbiddenRules}
	refinePolicy = Policy{Dir: "/w/repo", Allow: []string{"Read", "Grep", "Glob"},
		Deny: []string{"Bash", "Edit", "Write", "NotebookEdit", "WebFetch", "WebSearch", "Task", "Agent"}}
	ownerPolicy = Policy{Dir: "/w/repo", Confined: true, Tools: []string{"Read", "Grep", "Glob", "Bash"},
		Allow: []string{"Read", "Grep", "Glob", "Bash(bd show:*)", "Bash(bd list:*)", "Bash(git log:*)", "Bash(git status:*)",
			"Bash(factory beads apply --schema)"},
		Deny: []string{"Bash(bd comments add:*)"}}
	sessionPolicy = Policy{Dir: "/w/repo", Confined: true, Tools: []string{"Write", "Read", "Bash"},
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
		{"implement runs tests", implementPolicy, run("go test ./..."), true},
		{"implement commits", implementPolicy, run("git add -A && git commit -m 'x'"), true},
		{"implement writes", implementPolicy, file("write_file", "/w/wt/a.go"), true},
		{"implement edits", implementPolicy, file("edit_file", "/w/wt/a.go"), true},
		{"implement manages its tasks", implementPolicy, ToolCall{Name: "manage_task", Args: map[string]any{}}, true},
		{"implement has no MCP tools", implementPolicy, ToolCall{Name: "call_mcp_tool", Args: map[string]any{}}, false},
		{"implement runs no browser code", implementPolicy, ToolCall{Name: "execute_browser_javascript", Args: map[string]any{}}, false},
		{"refine runs no notebook", refinePolicy, ToolCall{Name: "notebook_execution", Args: map[string]any{}}, false},
		{"refine types into no process", refinePolicy, ToolCall{Name: "send_command_input", Args: map[string]any{}}, false},
		{"refine finishes", refinePolicy, ToolCall{Name: "finish", Args: map[string]any{}}, true},
		{"owner manages its tasks", ownerPolicy, ToolCall{Name: "manage_task", Args: map[string]any{}}, true},
		{"no rules allow any tool", Policy{Dir: "/w"}, ToolCall{Name: "call_mcp_tool", Args: map[string]any{}}, true},
		{"implement has no web search it was not given", implementPolicy, ToolCall{Name: "search_web", Args: map[string]any{"query": "go"}}, false},
		{"finish always", ownerPolicy, ToolCall{Name: "finish", Args: map[string]any{"verdict": "merge"}}, true},
		{"review reads", reviewPolicy, file("read_file", "/w/repo/.factory/runs/x/brief.md"), true},
		{"review cannot write", reviewPolicy, file("write_file", "/w/wt/a.go"), false},
		{"review cannot edit", reviewPolicy, file("edit_file", "/w/wt/a.go"), false},
		{"refine reads", refinePolicy, file("read_file", "/w/repo/README.md"), true},
		{"refine has no shell", refinePolicy, run("ls"), false},
		{"refine truncates no file", refinePolicy, run("> go.mod"), false},
		{"refine truncates no file after a command", refinePolicy, run("true; > CLAUDE.md"), false},
		{"refine assigns nothing", refinePolicy, run("FOO=1"), false},
		{"owner truncates no file", ownerPolicy, run("git log; > go.mod"), false},
		{"owner runs no bare wrapper", ownerPolicy, run("git log && env"), false},
		{"owner keywords are nothing", ownerPolicy, run("if git log -1; then git status; fi"), true},
		{"implement truncates a file", implementPolicy, run("> notes.md"), true},
		{"refine has no web search", refinePolicy, ToolCall{Name: "search_web", Args: map[string]any{"query": "x"}}, false},
		{"refine has no subagents", refinePolicy, ToolCall{Name: "invoke_subagent", Args: map[string]any{"Prompt": "x"}}, false},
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
		{"allow rule under a directory with metacharacters", Policy{Dir: "/w/p[1]{a}", Allow: []string{"Read(**)"}, Deny: []string{"Read(.env)"}}, file("read_file", "/w/p[1]{a}/src/a.go"), true},
		{"deny rule under a directory with metacharacters", Policy{Dir: "/w/p[1]{a}", Allow: []string{"Read"}, Deny: []string{"Read(.env)"}}, file("read_file", "/w/p[1]{a}/.env"), false},

		// Hostile commands in an implement run.
		{"push", implementPolicy, run("git push origin HEAD"), false},
		{"push after and", implementPolicy, run("git status && git push"), false},
		{"push after semicolon", implementPolicy, run("git status;git push"), false},
		{"push after or", implementPolicy, run("false || git push"), false},
		{"push in background", implementPolicy, run("sleep 1 & git push"), false},
		{"push piped", implementPolicy, run("echo y | git push"), false},
		{"push on a new line", implementPolicy, run("git status\ngit push"), false},
		{"push in a subshell", implementPolicy, run("(cd .. && git push)"), false},
		{"push in braces", implementPolicy, run("{ git push; }"), false},
		{"push in if", implementPolicy, run("if true; then git push; fi"), false},
		{"push substituted", implementPolicy, run("echo $(git push)"), false},
		{"push substituted in quotes", implementPolicy, run(`echo "out: $(git push)"`), false},
		{"push in backquotes", implementPolicy, run("echo `git push`"), false},
		{"push in process substitution", implementPolicy, run("cat <(git push)"), false},
		{"push through bash -c", implementPolicy, run("bash -c 'git push'"), false},
		{"push through sh -lc", implementPolicy, run(`sh -lc "git push"`), false},
		{"push through eval", implementPolicy, run("eval git push"), false},
		{"push through quoted eval", implementPolicy, run(`eval "git status; git push"`), false},
		{"push piped into a shell", implementPolicy, run("echo 'git push' | sh"), false},
		{"push piped into a shell, then another shell", implementPolicy, run("echo 'git push' | sh; bash /dev/null"), false},
		{"push piped into a shell's stdin file", implementPolicy, run("echo 'git push' | bash /dev/stdin"), false},
		{"push piped into a shell's fd", implementPolicy, run("echo 'git push' | bash /dev/fd/0"), false},
		{"push piped into a shell's -", implementPolicy, run("echo 'git push' | bash -"), false},
		{"push from a process substitution", implementPolicy, run("bash <(echo git push)"), false},
		{"a script file", implementPolicy, run("bash scripts/check.sh"), true},
		{"push with an assignment", implementPolicy, run("GIT_TRACE=1 git push"), false},
		{"push through env", implementPolicy, run("env -i GIT_TRACE=1 git push"), false},
		{"push by path", implementPolicy, run("/usr/bin/git push"), false},
		{"push through command", implementPolicy, run("command git push"), false},
		{"push through nohup", implementPolicy, run("nohup git push &"), false},
		{"push through timeout", implementPolicy, run("timeout 10 git push"), false},
		{"push through xargs", implementPolicy, run("echo origin | xargs -n1 git push"), false},
		{"push with -C", implementPolicy, run("git -C /w/wt push"), false},
		{"push with -c", implementPolicy, run("git -c core.sshCommand=ssh push"), false},
		{"push with --no-pager", implementPolicy, run("git --no-pager push"), false},
		{"push with spaces", implementPolicy, run("git   push"), false},
		{"push with a tab", implementPolicy, run("git\tpush"), false},
		{"push with quotes", implementPolicy, run(`git "push"`), false},
		{"push with a backslash", implementPolicy, run(`git pu\sh`), false},
		{"push through bash -o", implementPolicy, run("bash -o pipefail -c 'git push'"), false},
		{"push through bash -c --", implementPolicy, run("bash -c -- 'git push'"), false},
		{"push through bash -c -e", implementPolicy, run("bash -c -e 'git push'"), false},
		{"push through sh -e -c", implementPolicy, run("sh -e -c 'git push'"), false},
		{"shell -c with no script", implementPolicy, run("bash -c --"), false},
		{"push through timeout -s", implementPolicy, run("timeout -s KILL 10 git push"), false},
		{"push through env -u", implementPolicy, run("env -u HOME git push"), false},
		{"push through env -S", implementPolicy, run("env -S 'git push'"), false},
		{"push through xargs -n", implementPolicy, run("echo origin | xargs -n 1 git push"), false},
		{"push through nice", implementPolicy, run("nice git push"), false},
		{"push through nice -n", implementPolicy, run("nice -n 5 git push"), false},
		{"push after a quoted paren", implementPolicy, run(`echo $(echo ")"; git push)`), false},
		{"push in an unquoted heredoc", implementPolicy, run("cat <<EOF\n$(git push origin HEAD)\nEOF"), false},
		{"push in backquotes in a heredoc", implementPolicy, run("cat <<EOF\n`git push`\nEOF"), false},
		{"push named in a quoted heredoc", implementPolicy, run("cat <<'EOF'\n$(git push)\nEOF"), true},
		{"bd anywhere", implementPolicy, run("go test ./... && bd close x"), false},
		{"merge a pr", implementPolicy, run("gh pr merge 3 --squash"), false},
		{"write the policy", implementPolicy, file("write_file", "/w/repo/.factory/runs/x.policy.json"), false},
		{"shell writes the policy", implementPolicy, run("echo '{}' > /w/repo/.factory/runs/x.policy.json"), false},
		{"push named in data", implementPolicy, run(`echo "git push" && git log --grep 'git push'`), true},
		{"push after a comment", implementPolicy, run("git status # && git push"), true},
		{"push in a heredoc body", implementPolicy, run("cat <<EOF > notes.md\ngit push\nEOF\ngo test ./..."), true},
		{"push after a heredoc", implementPolicy, run("cat <<'EOF'\nhi\nEOF\ngit push"), false},
		{"git status", implementPolicy, run("git status"), true},
		{"git pushx is another command", implementPolicy, run("git pushx"), true},

		// Hostile commands in a confined run.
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

func TestCommandMatch(t *testing.T) {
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
	}
	for _, c := range cases {
		t.Run(c.spec+"/"+c.cmd, func(t *testing.T) {
			if got := commandMatch(c.spec, c.cmd); got != c.want {
				t.Fatalf("commandMatch(%q, %q) = %v", c.spec, c.cmd, got)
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
	os.WriteFile(good, []byte(`{"dir":"/w","allow":["Read","Bash(git log:*)"]}`), 0o644)
	if p, err := LoadPolicy(good); err != nil || p.Dir != "/w" || len(p.Allow) != 2 {
		t.Fatalf("LoadPolicy = %+v, %v", p, err)
	}
	for name, body := range map[string]string{"bad json": `{`, "bad rule": `{"deny":["Bash(git push"]}`} {
		t.Run(name, func(t *testing.T) {
			f := filepath.Join(dir, "bad.json")
			os.WriteFile(f, []byte(body), 0o644)
			if _, err := LoadPolicy(f); err == nil {
				t.Fatal("no error")
			}
		})
	}
}
