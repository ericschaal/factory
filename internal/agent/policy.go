package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// Policy is what a run may do, for adapters whose CLI cannot hold Claude
// Code's tool rules itself: the adapter writes it next to the run's log and
// names it in PolicyEnv, and `factory hook pretool` judges every tool call
// against it before the call runs. The rules are Claude Code's.
type Policy struct {
	Dir      string   `json:"dir"`             // the run's working directory: relative paths resolve here
	Confined bool     `json:"confined"`        // see Spec.Confined
	Tools    []string `json:"tools,omitempty"` // a confined run's built-in tools
	Allow    []string `json:"allow,omitempty"`
	Deny     []string `json:"deny,omitempty"`
	// Protect are files and directories no tool may write and no command may
	// name: the policy itself and the hook's configuration.
	Protect []string `json:"protect,omitempty"`
}

// PolicyEnv names the policy file in a run's environment.
const PolicyEnv = "FACTORY_POLICY"

// PolicyFor is the policy of a run of s.
func PolicyFor(s Spec, protect ...string) Policy {
	return Policy{Dir: s.Dir, Confined: s.Confined, Tools: s.Tools, Allow: s.AllowedTools, Deny: s.DisallowedTools, Protect: protect}
}

// LoadPolicy reads a policy file and checks its rules.
func LoadPolicy(file string) (Policy, error) {
	var p Policy
	b, err := os.ReadFile(file)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("policy %s: %w", file, err)
	}
	for _, r := range append(append([]string{}, p.Allow...), p.Deny...) {
		if _, err := parseRule(r); err != nil {
			return p, fmt.Errorf("policy %s: %w", file, err)
		}
	}
	return p, nil
}

// ToolCall is a call an agent is about to make, by its CLI's tool name.
type ToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// family is the Claude Code tools whose rules govern an agy tool, and the
// argument that rule specifiers are matched against.
type family struct {
	tools []string // Claude Code's names; a rule naming any of them applies
	kind  string   // "path", "command" or "" (rules with a specifier never allow)
	free  bool     // needs no permission in Claude Code: every run may use it
}

var (
	readFamily  = family{tools: []string{"Read", "Grep", "Glob"}, kind: "path"}
	editFamily  = family{tools: []string{"Edit", "Write", "MultiEdit", "NotebookEdit"}, kind: "path"}
	bashFamily  = family{tools: []string{"Bash"}, kind: "command"}
	fetchFamily = family{tools: []string{"WebFetch"}, kind: ""}
	webFamily   = family{tools: []string{"WebSearch"}, kind: ""}
	taskFamily  = family{tools: []string{"Task", "Agent"}, kind: ""}
	freeFamily  = family{free: true}
)

// agyTools maps the tool names agy's PreToolUse hook sees (its step types)
// to the Claude Code tools whose rules govern them. A search agy runs
// through run_command is a command, so it needs Bash.
var agyTools = map[string]family{
	"read_file": readFamily, "view_file": readFamily, "list_dir": readFamily,
	"grep_search": readFamily, "find_by_name": readFamily,
	"write_file": editFamily, "edit_file": editFamily, "write_to_file": editFamily,
	"replace_file_content": editFamily, "multi_replace_file_content": editFamily,
	"sed_file": editFamily, "notebook_edit": editFamily,
	"run_command":      bashFamily,
	"read_url_content": fetchFamily, "search_web": webFamily,
	"invoke_subagent": taskFamily, "define_subagent": taskFamily,
	"manage_subagents": taskFamily, "browser_subagent": taskFamily,
	// finish returns the result; the rest only report, wait or ask.
	"finish": freeFamily, "manage_task": freeFamily, "wait": freeFamily, "wait_5_seconds": freeFamily,
	"command_status": freeFamily, "ask_question": freeFamily, "send_message": freeFamily,
	"list_permissions": freeFamily,
}

// pathArgs are the argument names agy's file tools give their path in.
var pathArgs = []string{"Path", "AbsolutePath", "TargetFile", "File", "DirectoryPath", "SearchPath", "SearchDirectory"}

// Judge reports whether the call may run, and why not. A tool that needs no
// permission (finish, agy's way of returning the result, among them) always
// may. Any other tool needs an allow rule and no deny rule, except in an
// unconfined run with no allow rules; a tool no rule can name has no allow
// rule. A command runs only if every command in it would on its own.
func (p Policy) Judge(c ToolCall) (bool, string) {
	fam, known := agyTools[c.Name]
	if !known {
		if !p.Confined && len(p.Allow) == 0 {
			return true, ""
		}
		return false, c.Name + " is not one of this run's tools"
	}
	if fam.free {
		return true, ""
	}
	if p.Confined && !p.hasTool(fam) {
		return false, c.Name + " is not one of this run's tools"
	}
	var subjects []subject // what rule specifiers match: the path, or each command
	switch fam.kind {
	case "path":
		pth := stringArg(c.Args, pathArgs...)
		if pth == "" {
			return false, c.Name + " has no path to check"
		}
		pth = p.abs(pth)
		if fam.tools[0] == "Edit" {
			for _, pr := range p.Protect {
				if within(pth, pr) {
					return false, pth + " is protected"
				}
			}
		}
		subjects = []subject{{text: pth}}
	case "command":
		line := stringArg(c.Args, "CommandLine", "Command")
		if strings.TrimSpace(line) == "" {
			return false, c.Name + " has no command to check"
		}
		for _, pr := range p.Protect {
			for _, form := range spellings(pr) {
				if strings.Contains(line, form) {
					return false, "the command names " + pr + ", which is protected"
				}
			}
		}
		sh := parseShell(line)
		if p.Confined && sh.writes {
			return false, "a confined run may not redirect output to a file"
		}
		if p.Confined && sh.substitutes {
			return false, "a confined run may not use command substitution"
		}
		if sh.opaque && (p.Confined || len(p.Deny) > 0) {
			return false, "the command runs code that cannot be checked"
		}
		if len(sh.cmds) == 0 {
			subjects = []subject{{}}
		} else {
			subjects = make([]subject, len(sh.cmds))
			for i, cmd := range sh.cmds {
				subjects[i] = subject{text: sh.commands[i], cmd: cmd}
			}
		}
	default:
		subjects = []subject{{}}
	}
	for _, s := range subjects {
		for _, r := range p.Deny {
			if p.matches(r, fam, s, true) {
				return false, describe(c.Name, s.text) + " is refused by " + r
			}
		}
	}
	if !p.Confined && len(p.Allow) == 0 {
		return true, ""
	}
	for _, s := range subjects {
		allowed := false
		for _, r := range p.Allow {
			if p.matches(r, fam, s, false) {
				allowed = true
				break
			}
		}
		if !allowed {
			return false, describe(c.Name, s.text) + " is not on this run's allow list"
		}
	}
	return true, ""
}

func describe(tool, subject string) string {
	if subject == "" {
		return tool
	}
	return tool + " " + subject
}

func (p Policy) hasTool(f family) bool {
	for _, t := range p.Tools {
		for _, n := range f.tools {
			if t == n {
				return true
			}
		}
	}
	return false
}

func stringArg(args map[string]any, names ...string) string {
	for _, n := range names {
		if s, ok := args[n].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func (p Policy) abs(pth string) string {
	if strings.HasPrefix(pth, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			pth = filepath.Join(home, pth[2:])
		}
	}
	if !filepath.IsAbs(pth) {
		pth = filepath.Join(p.Dir, pth)
	}
	return filepath.Clean(pth)
}

// spellings are the ways a command can name an absolute path: as it is, and
// from the home directory when it is in it.
func spellings(pth string) []string {
	forms := []string{pth}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, err := filepath.Rel(home, pth); err == nil && !strings.HasPrefix(rel, "..") {
			forms = append(forms, "~/"+rel, "$HOME/"+rel, "${HOME}/"+rel)
		}
	}
	return forms
}

// within reports whether pth is dir or inside it.
func within(pth, dir string) bool {
	rel, err := filepath.Rel(dir, pth)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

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

type subject struct {
	text string
	cmd  shellCmd
}

// matches reports whether rule r covers s for a tool of family f. A
// specifier this code cannot read covers the subject when denying and not
// when allowing, so an odd rule never opens anything.
func (p Policy) matches(r string, f family, s subject, deny bool) bool {
	ru, err := parseRule(r)
	if err != nil {
		return deny
	}
	named := false
	for _, t := range f.tools {
		named = named || ru.tool == t
	}
	if !named {
		return false
	}
	if ru.bare || ru.spec == "*" {
		return true
	}
	switch f.kind {
	case "path":
		ok, err := doublestar.Match(p.rulePath(ru.spec), s.text)
		if err != nil {
			return deny
		}
		return ok
	case "command":
		return commandMatchCmd(ru.spec, s.cmd, deny)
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

// commandMatch matches one command against a Bash rule's specifier with
// Claude Code's semantics: "git push:*" is the command git push with any
// arguments, as is "git push *", a "*" elsewhere is any text, and anything
// else is that exact command.
func commandMatch(spec, cmd string) bool {
	prefix, ok := strings.CutSuffix(spec, ":*")
	if !ok {
		prefix, ok = strings.CutSuffix(spec, " *")
	}
	if ok {
		prefix = strings.Join(strings.Fields(prefix), " ")
		return cmd == prefix || strings.HasPrefix(cmd, prefix+" ")
	}
	spec = strings.Join(strings.Fields(spec), " ")
	if !strings.Contains(spec, "*") {
		return cmd == spec
	}
	return globStringMatch(spec, cmd)
}

func globStringMatch(pat, s string) bool {
	parts := strings.Split(pat, "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	re, err := regexp.Compile("^" + strings.Join(parts, ".*") + "$")
	return err == nil && re.MatchString(s)
}

// commandMatchCmd matches a parsed command against a Bash rule's specifier.
// When denying, dynamic words (expansions, substitutions, globs, braces) match
// conservatively so runtime expansion cannot hide a forbidden command or
// subcommand (such as `x=push; git $x` against `Bash(git push:*)`).
func commandMatchCmd(spec string, cmd shellCmd, deny bool) bool {
	if commandMatch(spec, cmd.text()) {
		return true
	}
	if !deny || !cmd.hasDynamic() {
		return false
	}
	prefix, isPrefix := strings.CutSuffix(spec, ":*")
	if !isPrefix {
		prefix, isPrefix = strings.CutSuffix(spec, " *")
	}
	if isPrefix {
		return wordsMayMatch(strings.Fields(prefix), true, cmd.words)
	}
	norm := strings.Join(strings.Fields(spec), " ")
	if !strings.Contains(norm, "*") {
		return wordsMayMatch(strings.Fields(norm), false, cmd.words)
	}
	return globWordsMayMatch(norm, cmd.words)
}

// wordsMayMatch reports whether cmdWords could expand at runtime into a word
// sequence matching pat (as a prefix when prefix is true, or exactly otherwise).
func wordsMayMatch(pat []string, prefix bool, cmdWords []shellWord) bool {
	if len(pat) == 0 {
		return prefix || len(cmdWords) == 0
	}
	cur := make([]bool, len(pat)+1)
	cur[0] = true
	for _, w := range cmdWords {
		next := make([]bool, len(pat)+1)
		for j := 0; j <= len(pat); j++ {
			if !cur[j] {
				continue
			}
			if j == len(pat) {
				if prefix || w.splittable {
					next[len(pat)] = true
				}
				continue
			}
			switch {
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
		cur = next
		if prefix && cur[len(pat)] {
			return true
		}
	}
	return cur[len(pat)]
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
