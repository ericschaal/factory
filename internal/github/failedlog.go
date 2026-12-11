package github

import (
	"bytes"
	"context"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/sh"
)

const (
	failedLineBytes = 8 << 10
	failedJobBytes  = 16 << 10
	failedLogBytes  = 64 << 10
	failedLogJobs   = 32
	omittedLog      = "[additional CI log output omitted]"
)

// FailedLog streams failed steps from gh, keeping the last lines of each
// job within byte budgets for the individual lines, jobs, and workflow.
func (c *Client) FailedLog(ctx context.Context, runID int64, lines int) (string, error) {
	if lines <= 0 {
		return "", nil
	}
	out := failedWorkflowLog{lines: lines, jobs: make(map[string]*failedJobLog)}
	err := sh.RunTo(ctx, c.Dir, &out, c.command(), "run", "view", strconv.FormatInt(runID, 10), "--log-failed")
	if err != nil {
		return "", err
	}
	out.completeLine()
	return out.text(), nil
}

type failedWorkflowLog struct {
	lines   int
	line    []byte
	clipped bool
	omitted bool
	names   []string
	jobs    map[string]*failedJobLog
}

type failedJobLog struct {
	lines []string
	bytes int
}

func (l *failedWorkflowLog) Write(p []byte) (int, error) {
	count := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		size := min(len(line), failedLineBytes-len(l.line))
		l.line = append(l.line, line[:size]...)
		l.clipped = l.clipped || size < len(line)
		if complete {
			l.completeLine()
		}
		p = rest
	}
	return count, nil
}

func (l *failedWorkflowLog) completeLine() {
	line, clipped := l.line, l.clipped
	l.line, l.clipped = l.line[:0], false
	// gh formats each row as job, step, and text separated by tabs.
	name, rest, ok := bytes.Cut(line, []byte{'\t'})
	if !ok {
		l.omitted = l.omitted || clipped
		return
	}
	_, body, ok := bytes.Cut(rest, []byte{'\t'})
	if !ok {
		l.omitted = l.omitted || clipped
		return
	}
	key := string(name)
	job := l.jobs[key]
	if job == nil {
		if len(l.names) == failedLogJobs {
			l.omitted = true
			return
		}
		job = &failedJobLog{}
		l.jobs[key], l.names = job, append(l.names, key)
	}
	msg := strings.ToValidUTF8(string(body), "?")
	if clipped {
		msg += " …"
	}
	job.lines = append(job.lines, msg)
	job.bytes += len(msg) + 1
	for len(job.lines) > l.lines || job.bytes > failedJobBytes {
		job.bytes -= len(job.lines[0]) + 1
		job.lines[0] = ""
		job.lines = job.lines[1:]
	}
}

func (l *failedWorkflowLog) text() string {
	var out strings.Builder
	const available = failedLogBytes - len(omittedLog) - 2
	for _, name := range l.names {
		job := l.jobs[name]
		if out.Len()+len(name)+job.bytes+5 > available {
			l.omitted = true
			break
		}
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString("== ")
		out.WriteString(name)
		out.WriteByte('\n')
		out.WriteString(strings.Join(job.lines, "\n"))
	}
	if l.omitted {
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString(omittedLog)
	}
	return out.String()
}
