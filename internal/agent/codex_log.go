package agent

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// Parse recovers a dispatcher's container run. Codex reports reset times
// in the container's local time, which defaults to UTC.
func (c *Codex) Parse(logPath string, now time.Time) agentrun.Result {
	var r agentrun.Result
	parseCodexContainerFile(logPath, &r, now)
	return r
}

func parseCodexContainerFile(path string, r *agentrun.Result, now time.Time) {
	parseCodexFile(path, r, now.UTC())
}

func parseCodexFile(path string, r *agentrun.Result, now time.Time) {
	f, offset, err := openRunLog(path)
	if err != nil {
		failedLog(r, err)
		return
	}
	defer f.Close()
	parseCodexLogFrom(f, offset, r, now)
}

// codexEvent is a line of codex exec --json.
type codexEvent struct {
	Model    string      `json:"model,omitempty"`
	Type     string      `json:"type"`
	ThreadID string      `json:"thread_id,omitempty"` // thread.started, threadTotalEvent, reviewUsageEvent
	Message  string      `json:"message,omitempty"`   // error
	Usage    *codexUsage `json:"usage,omitempty"`     // turn.completed, threadTotalEvent, reviewUsageEvent
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"` // turn.failed
	Item *struct {
		Type string `json:"type"` // "agent_message", "command_execution", "error" (a warning), …
		Text string `json:"text"`
	} `json:"item"` // item.completed
}

// codexUsage is a turn's token usage, summed over its thread so far:
// a resumed thread's turns count its earlier turns too. input_tokens holds
// the cached ones and output_tokens the reasoning ones.
type codexUsage struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
}

func (u codexUsage) minus(v codexUsage) codexUsage {
	return codexUsage{Input: u.Input - v.Input, Cached: u.Cached - v.Cached, CacheWrite: u.CacheWrite - v.CacheWrite, Output: u.Output - v.Output}
}

// threadTotalEvent is the line the factory writes in a run's log, before
// the run resumes a thread begun in other logs, with the thread's total
// from them: the parser counts only the run's own turns.
const threadTotalEvent = "factory.thread_total"

// markThreadTotal writes thread's last total in the other logs in the
// directory of logPath, when they have one, to logPath.
func markThreadTotal(logPath, thread string) error {
	total, ok, err := threadTotal(logPath, thread)
	if err != nil || !ok {
		return err
	}
	line, err := json.Marshal(codexEvent{Type: threadTotalEvent, ThreadID: thread, Usage: &total})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

// threadTotal is thread's last total in the logs next to logPath, but not
// in logPath. A running total only grows and one run at a time uses a
// thread, so the newest log with a completed turn on it has the largest:
// the logs are read newest first, up to that one.
func threadTotal(logPath, thread string) (codexUsage, bool, error) {
	logs, err := filepath.Glob(filepath.Join(filepath.Dir(logPath), "*.log"))
	if err != nil {
		return codexUsage{}, false, err
	}
	type log struct {
		path string
		mod  time.Time
	}
	var byAge []log
	for _, l := range logs {
		if l == logPath {
			continue
		}
		if fi, err := os.Stat(l); err == nil {
			byAge = append(byAge, log{l, fi.ModTime()})
		}
	}
	slices.SortFunc(byAge, func(a, b log) int {
		if c := b.mod.Compare(a.mod); c != 0 {
			return c
		}
		return strings.Compare(b.path, a.path)
	})
	for _, l := range byAge {
		b, err := os.ReadFile(l.path)
		if err != nil || !bytes.Contains(b, []byte(thread)) {
			continue
		}
		if t, ok := codexTotals(bytes.NewReader(b))[thread]; ok {
			return t, true, nil
		}
	}
	return codexUsage{}, false, nil
}

// codexTotals is each thread's last running total in a codex log.
func codexTotals(in io.Reader) map[string]codexUsage {
	totals := map[string]codexUsage{}
	thread := ""
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var e codexEvent
		if ln := sc.Bytes(); len(ln) == 0 || ln[0] != '{' || json.Unmarshal(ln, &e) != nil {
			continue
		}
		switch {
		case e.Type == "thread.started":
			thread = e.ThreadID
		case e.Type == "turn.completed" && e.Usage != nil:
			totals[thread] = *e.Usage
		}
	}
	return totals
}

// noRollout is what codex exec resume says of a thread it cannot find.
const noRollout = "no rollout found for thread id"

// parseCodexLog reads a codex exec --json log (its stderr mixed in, and the
// factory's own notes, which are not Codex's and skipped) and fills in the
// result fields. A resumed turn appends to the log, so only the
// last turn's message counts, and the run is judged on what came after the
// last turn that completed. Usage is each thread's last count in the log,
// less its total before the log, which markThreadTotal wrote.
// Codex reports no cost, so usage is marked NoPrice.
func parseCodexLog(in io.Reader, r *agentrun.Result, now time.Time) {
	parseCodexLogFrom(in, 0, r, now)
}

func parseCodexLogFrom(in io.Reader, offset int64, r *agentrun.Result, now time.Time) {
	l := codexLog{usage: map[string]codexUsage{}}
	err := scanRunLog(in, offset, func(ln []byte) {
		var e codexEvent
		if len(ln) == 0 || ln[0] != '{' || json.Unmarshal(ln, &e) != nil {
			if s := strings.TrimSpace(string(ln)); s != "" && !strings.HasPrefix(s, factoryNote) {
				l.since = append(l.since, s)
			}
			return
		}
		l.event(e, r)
	}, func() {
		l.text, l.failed, l.turned, l.since = "", "", false, nil
		r.SessionID = ""
	})

	r.IsError = l.failed != ""
	r.Text, r.Structured = "", nil
	switch {
	case l.failed != "":
		r.Text = cmp.Or(l.text, l.failed)
	case l.turned:
		r.Text = l.text
		r.Structured = typedResult(l.text)
	}
	var errs []error
	var limit *agentrun.LimitError
	for _, s := range l.since {
		if strings.Contains(s, noRollout) && !slices.Contains(errs, agentrun.ErrSessionNotFound) {
			// The resume started no thread: the turn before it is not this
			// run's result.
			r.IsError, r.Text, r.Structured = true, s, nil
			errs = append(errs, agentrun.ErrSessionNotFound)
		}
		if codexLimitRE.MatchString(s) {
			limit = &agentrun.LimitError{Line: s, Reset: codexReset(s, now)}
		}
	}
	if limit != nil {
		errs = append(errs, limit)
	}
	r.Err = errors.Join(errs...)
	failedLog(r, err)
}

// codexLog is what parseCodexLog has read of a log so far.
type codexLog struct {
	text   string // the last turn's final agent message
	failed string // why the last turn failed, if it did
	turned bool   // a turn has ended
	// since the last turn that completed: stderr lines and error events
	since  []string
	thread string
	model  string
	usage  map[string]codexUsage // a thread's last count
}

func (l *codexLog) event(e codexEvent, r *agentrun.Result) {
	switch e.Type {
	case "thread.started":
		l.text, l.failed, l.turned = "", "", false
		l.thread, l.model = e.ThreadID, e.Model
		r.SessionID = l.thread
	case "turn.started":
		l.text, l.failed, l.turned = "", "", false
		l.model = cmp.Or(e.Model, l.model)
	case "item.completed":
		if e.Item != nil && e.Item.Type == "agent_message" {
			l.text = e.Item.Text
		}
	case "turn.completed":
		l.turned, l.since = true, nil
		l.model = cmp.Or(e.Model, l.model)
		l.recordUsage(r, l.thread, l.model, e.Usage)
	case reviewUsageEvent:
		l.recordUsage(r, e.ThreadID, e.Model, e.Usage)
	case threadTotalEvent:
		if _, ok := l.usage[e.ThreadID]; !ok && e.Usage != nil {
			l.usage[e.ThreadID] = *e.Usage
		}
	case "turn.failed":
		l.turned, l.failed = true, "the turn failed"
		if e.Error != nil && e.Error.Message != "" {
			l.failed = e.Error.Message
			l.since = append(l.since, l.failed)
		}
	case "error":
		if e.Message != "" {
			l.since = append(l.since, e.Message)
		}
	}
}

// A resumed thread reports cumulative counters, including prior runs.
func (l *codexLog) recordUsage(r *agentrun.Result, id, model string, t *codexUsage) {
	if t == nil {
		return
	}
	b := l.usage[id]
	l.usage[id] = *t
	u := agentrun.Usage{
		Input:      t.Input - t.Cached - (b.Input - b.Cached),
		CacheRead:  t.Cached - b.Cached,
		CacheWrite: t.CacheWrite - b.CacheWrite,
		Output:     t.Output - b.Output,
	}
	if u != (agentrun.Usage{}) {
		u.NoPrice = true
		r.Record(model, u)
	}
}

// codexLimitRE matches Codex's usage limit ("You've hit your usage limit.
// … try again at 2:26 PM.") and a rate limit it gave up retrying.
var codexLimitRE = regexp.MustCompile(`(?i)usage limit|rate limit|429 Too Many Requests`)

var (
	codexDateRE  = regexp.MustCompile(`try again at ([A-Z][a-z]{2}) (\d{1,2})(?:st|nd|rd|th)?, (\d{4}) (\d{1,2}:\d{2} [AP]M)`)
	codexClockRE = regexp.MustCompile(`try again at (\d{1,2}:\d{2} [AP]M)`)
)

// codexReset reads when a usage limit resets from Codex's message, which
// gives a date and time or a time of day within the next 24 hours. Pass
// now in the zone where Codex ran. Zero if the message gives neither.
func codexReset(s string, now time.Time) time.Time {
	if m := codexDateRE.FindStringSubmatch(s); m != nil {
		t, err := time.ParseInLocation("Jan 2 2006 3:04 PM", m[1]+" "+m[2]+" "+m[3]+" "+m[4], now.Location())
		if err == nil {
			return t
		}
		return time.Time{}
	}
	m := codexClockRE.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}
	}
	c, err := time.Parse("3:04 PM", m[1])
	if err != nil {
		return time.Time{}
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), c.Hour(), c.Minute(), 0, 0, now.Location())
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}
