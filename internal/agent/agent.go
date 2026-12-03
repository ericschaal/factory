// Package agent starts headless agent runs. The dispatcher only knows the
// Backend interface: start an agent with this model and prompt in this
// directory, and say how it exited. Claude and Agy are its adapters.
package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Split reads a pinned model id, <provider>:<model> such as
// "claude:claude-opus-5-5", into its provider and the provider's own model id.
// An id with no provider gives provider "".
func Split(id string) (provider, model string) {
	provider, model, ok := strings.Cut(id, ":")
	if !ok {
		return "", id
	}
	return provider, model
}

// Spec is one run to start.
type Spec struct {
	Dir          string   // working directory
	Model        string   // the provider's model id, without the provider prefix
	Skill        string   // the factory skill to run, e.g. "implement-bead"; "" sends Prompt as it is
	Prompt       string   // the skill's arguments, or the whole prompt when Skill is ""
	SessionID    string   // the session to resume; for a new one the adapter may take it or pick its own
	Resume       bool     // resume SessionID instead of creating it
	AddDirs      []string // more directories the agent may use
	AllowedTools []string
	// DisallowedTools are refused even when allowed, such as "Bash(git push:*)".
	DisallowedTools []string
	PluginDir       string
	JSONSchema      string   // the result's JSON Schema; "" for a run with no typed result
	MaxTurns        int      // ends a headless run after this many turns; 0 for no limit
	Env             []string // extra KEY=value
	LogPath         string   // the run's full output
	PIDPath         string   // where the process id is written while it runs
	// Confined runs have only the built-in tools in Tools and no MCP server,
	// and refuse anything AllowedTools does not name instead of asking.
	Confined     bool
	Tools        []string
	SystemPrompt string // appended to the agent's system prompt
}

// Result is how a run ended.
type Result struct {
	ExitCode  int
	SessionID string // the run's session, to resume it

	Model        string // the model the run used, from its log
	Text         string // the agent's final message
	Structured   []byte // the typed result, nil if the run returned none
	IsError      bool
	ResumeFailed bool      // the session to resume was not found
	Limit        bool      // a usage or rate limit stopped the run
	LimitReset   time.Time // when the limit resets, zero if unknown
	LimitLine    string    // the raw line the limit was read from
	Killed       bool      // stopped by Kill
	Usage        Usage     // what every turn in the log used
}

// Usage is what a run used, summed over every turn in its log.
type Usage struct {
	CostUSD    float64 `json:"cost_usd,omitempty"`
	Input      int64   `json:"input,omitempty"`
	Output     int64   `json:"output,omitempty"`
	CacheRead  int64   `json:"cache_read,omitempty"`
	CacheWrite int64   `json:"cache_write,omitempty"`
	// Unpriced: a turn was stopped before it reported its cost. CostUSD
	// leaves it out, and the tokens hold what its messages showed so far.
	Unpriced bool `json:"unpriced,omitempty"`
}

// Run is a started run.
type Run interface {
	Wait() Result // blocks until the run exits
	Kill()        // stops the run and everything it started
	PID() int
}

// Backend starts runs of one provider.
type Backend interface {
	Start(ctx context.Context, s Spec) (Run, error)
	// Parse reads how a run ended from its log, for a run this process did
	// not start (left by a restart).
	Parse(logPath string, now time.Time) Result
	// Ask runs a short one-shot prompt with no tools and returns the answer
	// (the digest and other helper jobs).
	Ask(ctx context.Context, dir, model, prompt string) (string, error)
	// Probe checks, as cheaply as the provider allows, whether model is at
	// its usage limit: Result.Limit and LimitReset say. An error means the
	// check itself failed and says nothing about the limit.
	Probe(ctx context.Context, model string) (Result, error)
}

// Backends returns a backend for each provider this build supports, keyed by
// the provider prefix of a pinned model id (see Split). The dispatcher and the
// judgment evals both take theirs from here, so a new adapter reaches both.
func Backends() map[string]Backend {
	return map[string]Backend{"claude": &Claude{}, "agy": &Agy{}}
}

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
	Message *struct {
		ID    string       `json:"id"`
		Usage messageUsage `json:"usage"`
	} `json:"message"`
	// APIErrorType is "rate_limit_error" when a usage or rate limit ended
	// the run; the result text is then only a human line whose wording moves.
	APIErrorType  string `json:"api_error_type"`
	RateLimitInfo *struct {
		Status   string `json:"status"`   // "rejected" when the limit was hit
		ResetsAt int64  `json:"resetsAt"` // unix seconds
	} `json:"rate_limit_info"`
}

type modelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	CostUSD                  float64 `json:"costUSD"`
}

type messageUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

// ParseLog reads a run's stream-json log and fills in the result fields.
func ParseLog(path string, r *Result, now time.Time) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	var last *resultLine
	var rejectedUntil int64 // reset time of the last rejected rate_limit_event
	// Non-JSON lines (stderr): the turn that ended in the last result's, and
	// those since, from the start of a resumed turn when one has started.
	var before, plain []string
	// A resumed turn has started since the last result and not ended.
	open := false
	// The assistant messages since the last result, by id: a turn that was
	// stopped leaves only these.
	unreported := map[string]messageUsage{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		ln := sc.Bytes()
		if len(ln) > 0 && ln[0] == '{' {
			var rl resultLine
			if json.Unmarshal(ln, &rl) == nil {
				switch {
				case rl.Type == "result":
					last, open = &rl, false
					before, plain = plain, nil
					for _, m := range rl.Since {
						r.Usage.CostUSD += m.CostUSD
						r.Usage.Input += m.InputTokens
						r.Usage.Output += m.OutputTokens
						r.Usage.CacheRead += m.CacheReadInputTokens
						r.Usage.CacheWrite += m.CacheCreationInputTokens
					}
					clear(unreported)
				case rl.Type == "assistant" && rl.Message != nil:
					unreported[rl.Message.ID] = rl.Message.Usage
				case rl.Type == "system" && rl.Subtype == "init":
					// A resumed turn appends to the log: judge it on its own.
					rejectedUntil = 0
					// Its stderr starts here: what came after the last result
					// was the previous turn's.
					if last != nil {
						open, plain = true, nil
					}
					if rl.Model != "" {
						r.Model = rl.Model
					}
				case rl.Type == "rate_limit_event" && rl.RateLimitInfo != nil && rl.RateLimitInfo.Status == "rejected":
					rejectedUntil = rl.RateLimitInfo.ResetsAt
				}
			}
			continue
		}
		if s := strings.TrimSpace(string(ln)); s != "" {
			plain = append(plain, s)
			if len(plain) > 20 {
				plain = plain[1:]
			}
		}
	}
	for _, m := range unreported {
		r.Usage.Unpriced = true
		r.Usage.Input += m.InputTokens
		r.Usage.Output += m.OutputTokens
		r.Usage.CacheRead += m.CacheReadInputTokens
		r.Usage.CacheWrite += m.CacheCreationInputTokens
	}
	if last != nil {
		r.SessionID, r.Text, r.IsError = last.SessionID, last.Result, last.IsError
		// A resumed run appends to the same log: only the last result counts.
		r.Structured = nil
		if len(last.Structured) > 0 && string(last.Structured) != "null" {
			r.Structured = last.Structured
		}
		for _, e := range last.Errors {
			if strings.Contains(e, "No conversation found") {
				r.ResumeFailed = true
			}
		}
	}
	// The run is judged on its last turn: one still open after the last
	// result, or the one that ended in it. A turn that succeeded is never a
	// limit, whatever a hook or a tool printed.
	final := last
	if open {
		final = nil
	}
	if final != nil && !final.IsError {
		return
	}
	candidates := plain
	if final != nil {
		candidates = slices.Concat(before, plain, final.Errors, []string{final.Result})
	}
	for _, c := range candidates {
		if strings.Contains(c, "No conversation found") {
			r.ResumeFailed = true
		}
		if IsLimit(c) {
			r.Limit, r.LimitLine = true, c
			r.LimitReset = LimitReset(c, now)
		}
	}
	// The typed fields are the contract; the wording above is a fallback for
	// stderr and older CLIs.
	if final != nil && final.APIErrorType == "rate_limit_error" {
		r.Limit, r.LimitLine = true, final.Result
		if rejectedUntil > 0 {
			r.LimitReset = time.Unix(rejectedUntil, 0)
		} else if r.LimitReset.IsZero() {
			r.LimitReset = LimitReset(final.Result, now)
		}
	}
}

var limitRE = regexp.MustCompile(`(?i)(usage limit|rate limit|hit your (?:[\w-]+ )?limit|limit reached|limit will reset|out of extra usage)`)

// IsLimit reports whether an error line is a usage or rate limit. The match
// is loose on purpose: the wording changes, and the raw line is logged.
func IsLimit(s string) bool { return limitRE.MatchString(s) }

var (
	unixRE  = regexp.MustCompile(`\|(\d{10})\b`)
	clockRE = regexp.MustCompile(`(?i)resets?\s+(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?`)
)

// LimitReset reads the reset time from a limit message, zero if none.
func LimitReset(s string, now time.Time) time.Time {
	if m := unixRE.FindStringSubmatch(s); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		return time.Unix(n, 0)
	}
	m := clockRE.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}
	}
	h, _ := strconv.Atoi(m[1])
	min := 0
	if m[2] != "" {
		min, _ = strconv.Atoi(m[2])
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
	if h > 23 || min > 59 {
		return time.Time{}
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), h, min, 0, 0, now.Location())
	if !t.After(now) {
		t = t.Add(24 * time.Hour)
	}
	return t
}
