package agent

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strings"
)

// Block is something a sandboxed run tried and its sandbox or its rules
// refused.
type Block struct {
	Tried   string `json:"tried"`   // the tool, with its command or path
	Refused string `json:"refused"` // what said no: the agent's refusal, or the lines of the command's output
}

// sandboxBlocks is find for a sandboxed run and nil for any other: a confined
// run has no sandbox, and its refusals are the hook's.
func sandboxBlocks(s Spec, find func(io.Reader) []Block) func(io.Reader) []Block {
	if !sandboxed(s) {
		return nil
	}
	return find
}

// refusals are how a command says the sandbox stopped it: a write or a read
// outside what the run may touch (macOS, then Linux), and a host it could
// not reach. Other things say the same words, a failing test among them, so
// a Block is a lead for whoever tunes the sandbox, not a count.
var refusals = []string{"operation not permitted", "read-only file system", "permission denied",
	"could not resolve host", "connection refused"}

// refusedLines are the lines of a command's output that say a refusal, at
// most three: one command often repeats the same one.
func refusedLines(output string) string {
	var lines []string
	for _, ln := range strings.Split(output, "\n") {
		ln = strings.TrimSpace(ln)
		low := strings.ToLower(ln)
		for _, r := range refusals {
			if strings.Contains(low, r) {
				lines = append(lines, clip(ln, 300))
				break
			}
		}
		if len(lines) == 3 {
			break
		}
	}
	return strings.Join(lines, "; ")
}

// clip is s on one line, cut to n bytes.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

// blockLine is a Block as a line of a run's log. It is JSON, like the
// agents' own lines, so nothing that reads the log for the run's result
// takes a command's output quoted in it for the agent's words.
type blockLine struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	Block
}

// logBlocks appends to the run's log the blocks find reads in what the log
// gained after offset from: the turn that just ended, not the ones a resumed
// session ran before it.
func logBlocks(path string, from int64, find func(io.Reader) []Block) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return err
	}
	var out []byte
	for _, b := range find(f) {
		ln, err := json.Marshal(blockLine{Type: "factory", Subtype: "sandbox_block", Block: b})
		if err != nil {
			return err
		}
		out = append(append(out, ln...), '\n')
	}
	_, err = f.Write(out)
	return err
}

// logLines calls each for every JSON line of an agent's log.
func logLines(in io.Reader, each func(line []byte)) {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		if ln := sc.Bytes(); len(ln) > 0 && ln[0] == '{' {
			each(ln)
		}
	}
}

// claudeBlocks reads the blocks of a Claude Code stream-json log: the tool
// calls its rules refused, and the commands whose output says the sandbox
// stopped them.
func claudeBlocks(in io.Reader) []Block {
	type content struct {
		Type string `json:"type"`
		// A tool call.
		ID    string `json:"id"`
		Name  string `json:"name"`
		Input struct {
			Command  string `json:"command"`
			FilePath string `json:"file_path"`
			Path     string `json:"path"`
			URL      string `json:"url"`
		} `json:"input"`
		// Its result: text, or parts with text.
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	var (
		blocks []Block
		tried  = map[string]string{} // by tool call id
		denied = map[string]bool{}   // the calls a permission_denied line reported
	)
	logLines(in, func(ln []byte) {
		var l struct {
			Type      string          `json:"type"`
			Subtype   string          `json:"subtype"`
			ToolUseID string          `json:"tool_use_id"`
			Message   json.RawMessage `json:"message"`
			Reason    string          `json:"decision_reason"`
		}
		if json.Unmarshal(ln, &l) != nil {
			return
		}
		switch {
		case l.Type == "system" && l.Subtype == "permission_denied":
			var msg string
			_ = json.Unmarshal(l.Message, &msg)
			if l.Reason != "" {
				msg += " (" + l.Reason + ")"
			}
			denied[l.ToolUseID] = true
			blocks = append(blocks, Block{Tried: tried[l.ToolUseID], Refused: clip(msg, 300)})
		case l.Type == "assistant" || l.Type == "user":
			var m struct {
				Content []content `json:"content"`
			}
			if json.Unmarshal(l.Message, &m) != nil {
				return
			}
			for _, c := range m.Content {
				switch c.Type {
				case "tool_use":
					what := c.Input.Command
					for _, s := range []string{c.Input.FilePath, c.Input.Path, c.Input.URL} {
						if what == "" {
							what = s
						}
					}
					tried[c.ID] = clip(c.Name+" "+what, 500)
				case "tool_result":
					if denied[c.ToolUseID] {
						continue
					}
					text, r := resultText(c.Content), ""
					if strings.HasPrefix(tried[c.ToolUseID], "Bash ") {
						r = refusedLines(text)
					} else if c.IsError && strings.Contains(text, "denied by your permission settings") {
						// A deny rule on a file tool's path is reported only here.
						r = clip(strings.NewReplacer("<tool_use_error>", "", "</tool_use_error>", "").Replace(text), 300)
					}
					if r != "" {
						blocks = append(blocks, Block{Tried: tried[c.ToolUseID], Refused: r})
					}
				}
			}
		}
	})
	return blocks
}

// resultText is a tool result's text: a string, or the text parts of a list.
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text + "\n")
	}
	return b.String()
}

// agyBlocks reads the blocks of an agy stream-json log: the tool calls agy
// refused, the commands whose output says the sandbox stopped them, and the
// actions a turn ended on because nobody could approve them.
func agyBlocks(in io.Reader) []Block {
	var blocks []Block
	last := map[string]string{} // each tool's last call, by tool name
	logLines(in, func(ln []byte) {
		var l struct {
			Step *struct {
				State string `json:"state"`
				Tool  string `json:"tool_name"`
				Info  struct {
					Parameters map[string]any `json:"parameters"`
					Output     string         `json:"output"`
					Error      struct {
						Message string `json:"message"`
					} `json:"error"`
				} `json:"tool_info"`
			} `json:"step_update"`
			Result *struct {
				Denied []struct {
					Action string `json:"action"`
					Name   string `json:"display_name"`
				} `json:"denied_actions"`
			} `json:"result"`
		}
		if json.Unmarshal(ln, &l) != nil {
			return
		}
		if l.Result != nil {
			// agy names the tool it denied, not the call.
			for _, d := range l.Result.Denied {
				tried := last[d.Action]
				if tried == "" {
					tried = d.Action
				}
				blocks = append(blocks, Block{Tried: tried, Refused: "agy denied " + d.Action + " (" + d.Name + "): it needed an approval nobody could give"})
			}
			clear(last)
			return
		}
		st := l.Step
		if st == nil || st.Tool == "" {
			return
		}
		what := stringArg(st.Info.Parameters, append([]string{"CommandLine", "Command", "Url"}, pathArgs...)...)
		tried := clip(st.Tool+" "+what, 500)
		last[st.Tool] = tried
		refused := ""
		switch {
		case st.State == "ERROR" && strings.Contains(strings.ToLower(st.Info.Error.Message), "permission"):
			refused = clip(st.Info.Error.Message, 300)
		case st.State == "DONE" && st.Tool == "run_command":
			refused = refusedLines(st.Info.Output)
		}
		if refused != "" {
			blocks = append(blocks, Block{Tried: tried, Refused: refused})
		}
	})
	return blocks
}
