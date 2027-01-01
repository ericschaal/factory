package pipeline

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
)

func TestStatusHeader(t *testing.T) {
	now := time.Date(2027, 1, 4, 10, 0, 0, 0, time.Local) // Mon 10:00
	mon12 := time.Date(2027, 1, 4, 12, 30, 0, 0, time.Local)
	tue09 := time.Date(2027, 1, 5, 9, 15, 0, 0, time.Local)
	past := time.Date(2027, 1, 4, 9, 0, 0, 0, time.Local)

	cases := []struct {
		name      string
		running   bool
		ctrl      *config.Control
		ctrlErr   error
		runCap    int
		autoMerge bool
		want      string
	}{
		{
			name:      "running",
			running:   true,
			ctrl:      &config.Control{},
			runCap:    3,
			autoMerge: true,
			want:      "factory: running, cap 3, auto-merge true\n",
		},
		{
			name:      "running with nil control",
			running:   true,
			runCap:    2,
			autoMerge: false,
			want:      "factory: running, cap 2, auto-merge false\n",
		},
		{
			name:      "paused",
			running:   true,
			ctrl:      &config.Control{Paused: true},
			runCap:    2,
			autoMerge: false,
			want:      "factory: paused, cap 2, auto-merge false\n",
		},
		{
			name:      "stopped",
			running:   false,
			ctrl:      &config.Control{},
			runCap:    4,
			autoMerge: true,
			want:      "factory: stopped (no factory run), cap 4, auto-merge true\n",
		},
		{
			name:      "stopped takes precedence over paused",
			running:   false,
			ctrl:      &config.Control{Paused: true},
			runCap:    2,
			autoMerge: false,
			want:      "factory: stopped (no factory run), cap 2, auto-merge false\n",
		},
		{
			name:      "unreadable control state",
			running:   true,
			ctrlErr:   errors.New("state.json: unexpected EOF"),
			runCap:    3,
			autoMerge: true,
			want:      "factory: control state unreadable, new runs held (state.json: unexpected EOF)\n",
		},
		{
			name:    "multiple active limits sorted with expired omitted",
			running: true,
			ctrl: &config.Control{
				Limits: map[string]config.Limit{
					"codex":             {Until: tue09},
					"agy:Gemini Models": {Until: mon12},
					"expired-exact":     {Until: now},
					"expired-past":      {Until: past},
				},
			},
			runCap:    3,
			autoMerge: true,
			want:      "factory: running; agy:Gemini Models usage limit until Mon 12:30, codex usage limit until Tue 09:15, cap 3, auto-merge true\n",
		},
		{
			name:    "paused with active limit",
			running: true,
			ctrl: &config.Control{
				Paused: true,
				Limits: map[string]config.Limit{
					"claude": {Until: mon12},
				},
			},
			runCap:    1,
			autoMerge: false,
			want:      "factory: paused; claude usage limit until Mon 12:30, cap 1, auto-merge false\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := StatusHeader(c.running, c.ctrl, c.ctrlErr, c.runCap, c.autoMerge, now)
			if got != c.want {
				t.Errorf("got:\n%q\nwant:\n%q", got, c.want)
			}
		})
	}
}

func TestRenderNeedsYou(t *testing.T) {
	cases := []struct {
		name  string
		items []LeadItem
		want  string
	}{
		{
			name: "empty",
			want: "Nothing needs you\n",
		},
		{
			name: "answer only",
			items: []LeadItem{
				{Bead: "factory-5f6", Title: "Split it", Action: "answer", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
			},
			want: "Needs you\n" +
				"  answer factory-5f6 \"Split it\": Should it be split?  https://github.com/o/r/pull/3\n",
		},
		{
			name: "answer and merge",
			items: []LeadItem{
				{Bead: "t-1", Title: "Split it", Action: "answer", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
				{Bead: "t-2", Title: "Ship it", Action: "merge #4", Link: "https://github.com/o/r/pull/4"},
			},
			want: "Needs you\n" +
				"  answer   t-1 \"Split it\": Should it be split?  https://github.com/o/r/pull/3\n" +
				"  merge #4 t-2 \"Ship it\"  https://github.com/o/r/pull/4\n",
		},
		{
			name: "long and varied bead ids",
			items: []LeadItem{
				{Bead: "factory-5f6", Title: "Split it", Action: "answer", Detail: "I'll split it.", Link: "https://github.com/o/r/pull/3"},
				{Bead: "factory-tpu.12", Title: "Ship it", Action: "merge #123", Link: "https://github.com/o/r/pull/123"},
			},
			want: "Needs you\n" +
				"  answer     factory-5f6    \"Split it\": I'll split it.  https://github.com/o/r/pull/3\n" +
				"  merge #123 factory-tpu.12 \"Ship it\"  https://github.com/o/r/pull/123\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RenderNeedsYou(c.items)
			if got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
			if len(c.items) < 2 {
				return
			}
			lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")[1:]
			beadCol := strings.Index(lines[0], c.items[0].Bead)
			titleCol := strings.Index(lines[0], fmt.Sprintf("%q", c.items[0].Title))
			for i, it := range c.items {
				if n := strings.Count(lines[i], it.Bead); n != 1 {
					t.Errorf("row %d mentions %q %d times: %q", i, it.Bead, n, lines[i])
				}
				if col := strings.Index(lines[i], it.Bead); col != beadCol {
					t.Errorf("row %d bead col = %d, want %d:\n%s", i, col, beadCol, got)
				}
				if col := strings.Index(lines[i], fmt.Sprintf("%q", it.Title)); col != titleCol {
					t.Errorf("row %d title col = %d, want %d:\n%s", i, col, titleCol, got)
				}
			}
		})
	}
}

func TestRenderStatus(t *testing.T) {
	cases := []struct {
		name    string
		st      RepoStatus
		holders map[string]string
		want    string
	}{
		{
			name: "empty",
			want: "",
		},
		{
			name: "listed beads with and without PR link",
			st: RepoStatus{
				Listed: []StatusRow{
					{ID: "t-1", Title: "Ship it", Stage: beadtype.StageReview, Word: "working", PR: "https://github.com/o/r/pull/42"},
					{ID: "t-2", Title: "Start it", Stage: beadtype.StageImplement, Word: "working"},
				},
			},
			want: "  review   working   t-1            \"Ship it\"  https://github.com/o/r/pull/42\n" +
				"  implement working   t-2            \"Start it\"\n",
		},
		{
			name: "listed bead with PR and each waiting count",
			st: RepoStatus{
				Listed: []StatusRow{
					{ID: "t-1", Title: "Fix parser", Stage: beadtype.StageCI, Word: "waiting", PR: "https://github.com/o/r/pull/7"},
				},
				Slot:      2,
				Dep:       3,
				Work:      map[string]int{"area:ui": 1, "area:api": 4},
				ToApprove: 2,
				Unplanned: 5,
			},
			holders: map[string]string{
				"area:api": "t-10",
				"area:ui":  "t-11",
			},
			want: "  ci       waiting   t-1            \"Fix parser\"  https://github.com/o/r/pull/7\n" +
				"  2 more bead(s) waiting for an agent slot\n" +
				"  3 bead(s) waiting on a dependency\n" +
				"  4 bead(s) waiting on area:api, held by t-10\n" +
				"  1 bead(s) waiting on area:ui, held by t-11\n" +
				"  2 bead(s) ready in the Backlog name a risk and wait for you to approve them (factory approve <id>)\n" +
				"  5 bead(s) with no stage, waiting for planning\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RenderStatus(c.st, c.holders)
			if got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}
