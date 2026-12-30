package agent

import (
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// Parse reads a run's log. It runs no command: a limit it cannot read from
// the log is left to the run's exit, which looks up the quota.
func (a *Agy) Parse(logPath string, _ time.Time) agentrun.Result {
	var r agentrun.Result
	parseAgyFile(logPath, &r)
	return r
}

func parseAgyFile(path string, r *agentrun.Result) {
	f, offset, err := openRunLog(path)
	if err != nil {
		failedLog(r, err)
		return
	}
	defer f.Close()
	parseAgyLogFrom(f, offset, r)
}

// agyLine is a stream-json line of agy: the init line, a step, or the
// result.
type agyLine struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Init           *struct {
		Model string `json:"model"`
	} `json:"init"`
	Step *struct {
		ConversationID string     `json:"conversation_id"`
		Index          int        `json:"step_index"`
		Usage          *agyTokens `json:"usage"`
	} `json:"step_update"`
	Result *struct {
		ConversationID string          `json:"conversation_id"`
		Status         string          `json:"status"` // "SUCCESS" or "ERROR"
		Response       string          `json:"response"`
		Error          string          `json:"error"`
		Structured     json.RawMessage `json:"structured_output"`
	} `json:"result"`
}

// agyTokens is a step's token usage. total_tokens is input_tokens plus
// output_tokens, so output_tokens already holds thinking_tokens.
type agyTokens struct {
	Input     int64 `json:"input_tokens"`
	Output    int64 `json:"output_tokens"`
	CacheRead int64 `json:"cache_read_tokens"`
}

// agyStep names a step of a conversation.
type agyStep struct {
	conversation string
	index        int
}

// parseAgyLog reads an agy stream-json log and fills in the result fields.
// A resumed turn appends to the log, so only the last turn's result counts.
// Usage is summed over the steps in the log, each step once: a result line's
// usage adds up the whole conversation, including turns of earlier runs
// whose logs this is not. agy reports no cost, so usage is marked NoPrice.
func parseAgyLog(in io.Reader, r *agentrun.Result) {
	parseAgyLogFrom(in, 0, r)
}

func parseAgyLogFrom(in io.Reader, offset int64, r *agentrun.Result) {
	var last *agyLine
	type stepUsage struct {
		model  string
		tokens agyTokens
	}
	steps := map[agyStep]stepUsage{}
	err := scanRunLog(in, offset, func(ln []byte) {
		var l agyLine
		if len(ln) > 0 && ln[0] == '{' && json.Unmarshal(ln, &l) == nil {
			switch {
			case l.Event == "init":
				last = nil
				r.SessionID = l.ConversationID
				if l.Init != nil && l.Init.Model != "" {
					r.Model = l.Init.Model
				}
			case l.Event == "result" && l.Result != nil:
				last = &l
			case l.Step != nil && l.Step.Usage != nil:
				steps[agyStep{l.Step.ConversationID, l.Step.Index}] = stepUsage{model: r.Model, tokens: *l.Step.Usage}
			}
		}
	}, func() {
		last = nil
		r.SessionID = ""
	})
	for _, step := range steps {
		s := step.tokens
		if s.Input != 0 || s.Output != 0 || s.CacheRead != 0 {
			r.Record(step.model, agentrun.Usage{Input: s.Input, Output: s.Output, CacheRead: s.CacheRead, NoPrice: true})
		}
	}
	r.Structured = nil
	if last != nil {
		res := last.Result
		if res.ConversationID != "" {
			r.SessionID = res.ConversationID
		}
		r.IsError = res.Status != "SUCCESS"
		r.Text = res.Response
		if r.Text == "" {
			r.Text = res.Error
		}
		if !r.IsError && len(res.Structured) > 0 && string(res.Structured) != "null" {
			r.Structured = res.Structured
		}
		if r.IsError && strings.Contains(res.Error, "conversation") && strings.Contains(res.Error, "not found") {
			r.Err = agentrun.ErrSessionNotFound
		}
	}
	failedLog(r, err)
}
