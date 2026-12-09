package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// Policy is what a confined run (Spec.Confined) may do, for adapters whose
// CLI cannot hold Claude Code's tool rules itself: the adapter writes it next
// to the run's log and names it in PolicyEnv, and `factory hook pretool`
// judges every tool call against it before the call runs. The rules are
// Claude Code's. A run that is not confined runs in a container instead.
type Policy struct {
	Dir   string   `json:"dir"`             // the run's working directory: relative paths resolve here
	Tools []string `json:"tools,omitempty"` // the run's built-in tools
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
	// Protect are files and directories no tool may write and no command may
	// name: the policy itself and the hook's configuration.
	Protect []string `json:"protect,omitempty"`
}

// PolicyEnv names the policy file in a run's environment.
const PolicyEnv = "FACTORY_POLICY"

// PolicyFor is the policy of a confined run of s.
func PolicyFor(s Spec, protect ...string) Policy {
	return Policy{Dir: s.Dir, Tools: s.Tools, Allow: s.AllowedTools, Deny: s.DisallowedTools, Protect: protect}
}

// factoryBin is the factory binary a hook runs: bin, or this executable
// when bin is "".
func factoryBin(bin string) (string, error) {
	if bin != "" {
		return bin, nil
	}
	return os.Executable()
}

// savePolicy writes a confined run's policy to file.
func savePolicy(file string, p Policy) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o644)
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

// family is the Claude Code tools whose rules govern a hook's tool, and the
// argument that rule specifiers are matched against.
type family struct {
	tools []string // Claude Code's names; a rule naming any of them applies
	kind  subjectKind
	free  bool // needs no permission in Claude Code: every run may use it
}

// subjectKind is what a family's rule specifiers are matched against.
type subjectKind int

const (
	noSubject      subjectKind = iota // a rule with a specifier never allows
	pathSubject                       // the file the call names
	commandSubject                    // each command the call would run
)

var (
	readFamily  = family{tools: []string{"Read", "Grep", "Glob"}, kind: pathSubject}
	editFamily  = family{tools: []string{"Edit", "Write", "MultiEdit", "NotebookEdit"}, kind: pathSubject}
	bashFamily  = family{tools: []string{"Bash"}, kind: commandSubject}
	fetchFamily = family{tools: []string{"WebFetch"}}
	webFamily   = family{tools: []string{"WebSearch"}}
	taskFamily  = family{tools: []string{"Task", "Agent"}}
	freeFamily  = family{free: true}
)

// hookTools maps the tool names agy's PreToolUse hook sees (its step types)
// to the Claude Code tools whose rules govern them. A search agy runs
// through run_command is a command, so it needs Bash.
var hookTools = map[string]family{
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
// may. Any other tool must be one of the run's tools, with an allow rule and
// no deny rule; a tool no rule can name has no allow rule. A command runs
// only if every command in it would on its own, and may not write a file by
// redirecting, substitute a command's output or run code that cannot be
// checked.
func (p Policy) Judge(c ToolCall) (bool, string) {
	fam, known := hookTools[c.Name]
	if !known {
		return false, c.Name + " is not one of this run's tools"
	}
	if fam.free {
		return true, ""
	}
	if !p.hasTool(fam) {
		return false, c.Name + " is not one of this run's tools"
	}
	subjects, refusal := p.subjects(c, fam)
	if refusal != "" {
		return false, refusal
	}
	for _, s := range subjects {
		for _, r := range p.Deny {
			if p.matches(r, fam, s, true) {
				return false, describe(c.Name, s.text) + " is refused by " + r
			}
		}
	}
	for _, s := range subjects {
		if !slices.ContainsFunc(p.Allow, func(r string) bool { return p.matches(r, fam, s, false) }) {
			return false, describe(c.Name, s.text) + " is not on this run's allow list"
		}
	}
	return true, ""
}

// subjects is what rule specifiers are matched against for the call: the
// path, or each command. A call that may not run whatever the rules say has
// none, and the reason.
func (p Policy) subjects(c ToolCall, fam family) ([]subject, string) {
	switch fam.kind {
	case pathSubject:
		return p.pathSubjects(c, fam)
	case commandSubject:
		return p.commandSubjects(c)
	}
	return []subject{{}}, ""
}

func (p Policy) pathSubjects(c ToolCall, fam family) ([]subject, string) {
	pth := stringArg(c.Args, pathArgs...)
	if pth == "" {
		return nil, c.Name + " has no path to check"
	}
	pth = p.abs(pth)
	if fam.tools[0] == "Edit" {
		for _, pr := range p.Protect {
			if within(pth, pr) {
				return nil, pth + " is protected"
			}
		}
	}
	return []subject{{text: pth}}, ""
}

func (p Policy) commandSubjects(c ToolCall) ([]subject, string) {
	line := stringArg(c.Args, "CommandLine", "Command")
	if strings.TrimSpace(line) == "" {
		return nil, c.Name + " has no command to check"
	}
	for _, pr := range p.Protect {
		for _, form := range spellings(pr) {
			if strings.Contains(line, form) {
				return nil, "the command names " + pr + ", which is protected"
			}
		}
	}
	sh := parseShell(line)
	switch {
	case sh.writes:
		return nil, "a confined run may not redirect output to a file"
	case sh.substitutes:
		return nil, "a confined run may not use command substitution"
	case sh.opaque:
		return nil, "the command runs code that cannot be checked"
	case len(sh.cmds) == 0:
		return []subject{{}}, ""
	}
	subjects := make([]subject, len(sh.cmds))
	for i, cmd := range sh.cmds {
		subjects[i] = subject{text: cmd.text(), cmd: cmd}
	}
	return subjects, ""
}

func describe(tool, subject string) string {
	if subject == "" {
		return tool
	}
	return tool + " " + subject
}

func (p Policy) hasTool(f family) bool {
	return slices.ContainsFunc(p.Tools, func(t string) bool { return slices.Contains(f.tools, t) })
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

// matches reports whether the specifier covers the command cmd as written.
func (b bashSpec) matches(cmd string) bool {
	return b.matchesText(cmd, false)
}

// matchesText is matches, with the choice of whether a "*" standing alone
// between two words may also match no word at all.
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

func commandMatch(spec, cmd string) bool {
	return parseBashSpec(spec).matches(cmd)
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
