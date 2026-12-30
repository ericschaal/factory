package agent

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// resultLine is a stream-json line: the final result, the init line (Model),
// or a rate_limit_event.
type resultLine struct {
	Type       string          `json:"type"`
	Subtype    string          `json:"subtype"`
	IsError    bool            `json:"is_error"`
	Result     string          `json:"result"`
	SessionID  string          `json:"session_id"`
	Errors     []string        `json:"errors"`
	Structured json.RawMessage `json:"structured_output"`
	Model      string          `json:"model"`
	// Since is what the session used since its previous result, by model.
	// total_cost_usd is not used: it keeps counting across a resume, so it
	// holds the earlier runs of the session too.
	Since map[string]modelUsage `json:"model_usage_since_last_result"`
	// Message is an assistant line's message: its id and token usage.
	Message *assistantMessage `json:"message"`
	// APIErrorType is "rate_limit_error" when a usage or rate limit ended
	// the run; the result text is then only a human line whose wording moves.
	APIErrorType  string       `json:"api_error_type"`
	RateLimitInfo *claudeLimit `json:"rate_limit_info"`
}

type claudeLimit struct {
	Status   string `json:"status"`
	ResetsAt int64  `json:"resetsAt"` // unix seconds
}

type modelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	CostUSD                  float64 `json:"costUSD"`
}

type assistantMessage struct {
	ID    string       `json:"id"`
	Model string       `json:"model"`
	Usage messageUsage `json:"usage"`
}

type messageUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

func (m assistantMessage) tokens() agentrun.Usage {
	return agentrun.Usage{
		Input: m.Usage.InputTokens, Output: m.Usage.OutputTokens,
		CacheRead: m.Usage.CacheReadInputTokens, CacheWrite: m.Usage.CacheCreationInputTokens,
	}
}

// claudeLog is what parseLog has read of a stream-json log so far.
type claudeLog struct {
	last      *resultLine
	rateLimit *claudeLimit
	// Non-JSON lines (stderr): the turn that ended in the last result's, and
	// those since, from the start of a resumed turn when one has started.
	before, plain []string
	// A resumed turn has started since the last result and not ended.
	open bool
	// The assistant messages since the last result, by id: a turn that was
	// stopped leaves only these.
	unreported map[string]assistantMessage
}

// parseLog reads a run's stream-json log and fills in the result fields.
func parseLog(path string, r *agentrun.Result, now time.Time) {
	f, offset, err := openRunLog(path)
	if err != nil {
		failedLog(r, err)
		return
	}
	defer f.Close()
	parseClaudeLogFrom(f, offset, r, now)
}

func parseClaudeLogFrom(in io.Reader, offset int64, r *agentrun.Result, now time.Time) {
	l := claudeLog{unreported: map[string]assistantMessage{}}
	err := scanRunLog(in, offset, func(line []byte) { l.line(line, r) }, func() {
		l.flushMessages(r)
		r.SessionID = ""
		l.last, l.before, l.plain, l.open, l.rateLimit = nil, nil, nil, false, nil
	})
	l.flushMessages(r)
	// A resumed turn that is still open has no final result of its own.
	final := l.last
	if l.open {
		final = nil
	}
	resumeFailed := false
	r.Text, r.Structured, r.IsError = "", nil, false
	if final != nil {
		r.SessionID, r.Text, r.IsError = final.SessionID, final.Result, final.IsError
		if !final.IsError && len(final.Structured) > 0 && string(final.Structured) != "null" {
			r.Structured = final.Structured
		}
		resumeFailed = slices.ContainsFunc(final.Errors, noConversation)
	}
	var limit *agentrun.LimitError
	if final == nil || final.IsError {
		lines := l.plain
		if final != nil {
			lines = slices.Concat(l.before, l.plain, final.Errors, []string{final.Result})
		}
		resumeFailed = resumeFailed || slices.ContainsFunc(lines, noConversation)
		limit = l.limit(final, lines, now)
	}
	var errs []error
	if resumeFailed {
		errs = append(errs, agentrun.ErrSessionNotFound)
	}
	if limit != nil {
		limit.Model = r.Model
		errs = append(errs, limit)
	}
	r.Err = errors.Join(errs...)
	failedLog(r, err)
}

// line reads one line of the log: a stream-json event, or stderr.
func (l *claudeLog) line(ln []byte, r *agentrun.Result) {
	if len(ln) > 0 && ln[0] == '{' {
		var rl resultLine
		if json.Unmarshal(ln, &rl) == nil {
			l.event(&rl, r)
		}
		return
	}
	if s := strings.TrimSpace(string(ln)); s != "" {
		l.plain = append(l.plain, s)
		if len(l.plain) > 20 {
			l.plain = l.plain[1:]
		}
	}
}

func (l *claudeLog) event(rl *resultLine, r *agentrun.Result) {
	switch {
	case rl.Type == "result":
		l.result(rl, r)
	case rl.Type == "assistant" && rl.Message != nil && rl.Message.ID != "":
		l.unreported[rl.Message.ID] = *rl.Message
	case rl.Type == "system" && rl.Subtype == "init":
		l.init(rl, r)
	case rl.Type == "rate_limit_event" && rl.RateLimitInfo != nil:
		l.rateLimit = rl.RateLimitInfo
	}
}

func (l *claudeLog) flushMessages(r *agentrun.Result) {
	for _, m := range l.unreported {
		u := m.tokens()
		if u != (agentrun.Usage{}) {
			u.Unpriced = true
			r.Record(m.Model, u)
		}
	}
	clear(l.unreported)
}

// result ends a turn, and adds what it used to r.
func (l *claudeLog) result(rl *resultLine, r *agentrun.Result) {
	l.last, l.open = rl, false
	l.before, l.plain = l.plain, nil
	if len(rl.Since) == 0 {
		l.flushMessages(r)
		return
	}
	for model, m := range rl.Since {
		r.Record(model, agentrun.Usage{
			Input: m.InputTokens, Output: m.OutputTokens, CostUSD: m.CostUSD,
			CacheRead: m.CacheReadInputTokens, CacheWrite: m.CacheCreationInputTokens,
		})
	}
	clear(l.unreported)
}

// init starts a turn.
func (l *claudeLog) init(rl *resultLine, r *agentrun.Result) {
	// A resumed turn appends to the log: judge it on its own.
	l.rateLimit = nil
	// Its stderr starts here: what came after the last result
	// was the previous turn's.
	if l.last != nil {
		l.open, l.plain = true, nil
	}
	if rl.Model != "" {
		r.Model = rl.Model
	}
	// A turn stopped before its result leaves its session here.
	if rl.SessionID != "" {
		r.SessionID = rl.SessionID
	}
}

// limit is the usage or rate limit that ended the last turn, nil if none:
// final is its result, nil when it has none, and lines are its error lines.
func (l *claudeLog) limit(final *resultLine, lines []string, now time.Time) *agentrun.LimitError {
	// A rejected turn can be interrupted before its final result.
	rejected := l.rateLimit != nil && l.rateLimit.Status == "rejected"
	typed := final != nil && final.APIErrorType == "rate_limit_error"
	var line string
	for _, c := range lines {
		if isLimit(c) {
			line = c
		}
	}
	if !rejected && !typed && line == "" {
		return nil
	}
	reset := limitReset(line, now)
	if typed {
		line = cmp.Or(final.Result, line)
		if reset.IsZero() {
			reset = limitReset(line, now)
		}
	}
	if rejected && l.rateLimit.ResetsAt > 0 {
		reset = time.Unix(l.rateLimit.ResetsAt, 0)
	}
	return &agentrun.LimitError{Line: cmp.Or(line, "Claude rejected the turn at its usage limit"), Reset: reset}
}

// noConversation reports whether an error line of Claude Code says the
// session to resume does not exist.
func noConversation(s string) bool { return strings.Contains(s, "No conversation found") }

var limitRE = regexp.MustCompile(`(?i)(usage limit|rate limit|hit your (?:[\w-]+ )?limit|limit reached|limit will reset|out of extra usage)`)

// isLimit reports whether an error line of Claude Code is a usage or rate
// limit. The match is loose on purpose: the wording changes, and the raw
// line is logged.
func isLimit(s string) bool { return limitRE.MatchString(s) }

var (
	unixRE   = regexp.MustCompile(`\|(\d{10})\b`)
	accessRE = regexp.MustCompile(`regain access on (\d{4}-\d{2}-\d{2} at \d{2}:\d{2}) UTC\b`)
	clockRE  = regexp.MustCompile(`(?i)resets?\s+(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?`)
)

// limitReset reads the reset time from a limit message of Claude Code, zero
// if none.
func limitReset(s string, now time.Time) time.Time {
	if m := unixRE.FindStringSubmatch(s); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		return time.Unix(n, 0)
	}
	if m := accessRE.FindStringSubmatch(s); m != nil {
		if t, err := time.Parse("2006-01-02 at 15:04", m[1]); err == nil {
			return t
		}
	}
	m := clockRE.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}
	}
	h, _ := strconv.Atoi(m[1])
	minute := 0
	if m[2] != "" {
		minute, _ = strconv.Atoi(m[2])
	}
	switch strings.ToLower(m[3]) {
	case "pm":
		if h < 12 {
			h += 12
		}
	case "am":
		if h == 12 {
			h = 0
		}
	}
	if h > 23 || minute > 59 {
		return time.Time{}
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), h, minute, 0, 0, now.Location())
	if !t.After(now) {
		t = t.Add(24 * time.Hour)
	}
	return t
}
