package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestRenderNeedsYou(t *testing.T) {
	cases := []struct {
		name  string
		items []leadItem
		want  string
	}{
		{
			name: "empty",
			want: "Nothing needs you\n",
		},
		{
			name: "answer only",
			items: []leadItem{
				{Bead: "factory-5f6", Title: "Split it", Action: "answer", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
			},
			want: "Needs you\n" +
				"  answer factory-5f6 \"Split it\": Should it be split?  https://github.com/o/r/pull/3\n",
		},
		{
			name: "answer and merge",
			items: []leadItem{
				{Bead: "t-1", Title: "Split it", Action: "answer", Detail: "Should it be split?", Link: "https://github.com/o/r/pull/3"},
				{Bead: "t-2", Title: "Ship it", Action: "merge #4", Link: "https://github.com/o/r/pull/4"},
			},
			want: "Needs you\n" +
				"  answer   t-1 \"Split it\": Should it be split?  https://github.com/o/r/pull/3\n" +
				"  merge #4 t-2 \"Ship it\"  https://github.com/o/r/pull/4\n",
		},
		{
			name: "long and varied bead ids",
			items: []leadItem{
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
			got := renderNeedsYou(c.items)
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

func TestStatusWord(t *testing.T) {
	for _, c := range []struct {
		name string
		b    beads.Bead
		want string
	}{
		{"agent", beads.Bead{Status: "in_progress", Assignee: "factory-123", Labels: []string{beads.StageImplement}}, "working"},
		{"hand claim", beads.Bead{Status: "in_progress", Assignee: "eric", Labels: []string{beads.StageImplement}}, "held:eric"},
		{"taken over", beads.Bead{Status: "blocked", Labels: []string{beads.StageReview}}, "held"},
		{"unstarted", beads.Bead{Status: "open", Labels: []string{beads.StageImplement}}, "queued"},
		{"review slot", beads.Bead{Status: "open", Labels: []string{beads.StageReview}}, "queued"},
		{"ci", beads.Bead{Status: "open", Labels: []string{beads.StageCI}}, "waiting"},
		{"merge line", beads.Bead{Status: "open", Labels: []string{beads.StageMerge}}, "waiting"},
		{"drop requested", beads.Bead{Status: "in_progress", Assignee: "factory-123", Labels: []string{beads.StageImplement, beads.DropRequested}}, "dropping"},
	} {
		if got := statusWord(&c.b); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A needs-human bead is listed with the first line of its question and its PR.
func TestE2EStatusNeedsYouAnswer(t *testing.T) {
	h := newHarness(t, 1, true)
	id := h.bead("Asks", "a.txt", "a\n")
	pr := "https://github.com/o/r/pull/9"
	rec := runrec.Write{Run: "r1", Mode: "new", Outcome: "needs-human", PR: pr,
		Started: time.Now(), Ended: time.Now(),
		Question: &contract.Question{Proposal: "I'll split it in two.", Ask: "Split it?",
			Options: []contract.Option{{Choice: "yes", Consequence: "two PRs"}, {Choice: "no", Consequence: "one PR"}}, Pick: "A", Why: "small"}}
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, &rec, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	st := Status(h.ctx, h.global, h.d.Control, h.d.Repos, h.d.Now())
	want := "Needs you\n  answer " + id + ` "Asks": I'll split it in two.  ` + pr
	if !strings.Contains(st, want) || strings.Contains(st, "Split it?") {
		t.Fatalf("status = \n%s", st)
	}
	_, rest, ok := strings.Cut(st, "\n\n"+h.r.Name)
	if !ok {
		t.Fatalf("no %s section in status:\n%s", h.r.Name, st)
	}
	if strings.Contains(rest, id) {
		t.Errorf("bead listed outside the section:\n%s", st)
	}
	// The lead picks the other option from Tell me more; the answer spells it out.
	h.d.HandleReply(h.ctx, notify.Reply{Data: answerData("t", id, rec.Question.ID, "B")})
	if s, _, _ := pipeline.LoadState(h.show(id)); s.Answer != "Go with B: no." || h.show(id).Status != "open" {
		t.Errorf("after B: status %s, answer %q", h.show(id).Status, s.Answer)
	}
}

func TestAnswerDataLimit(t *testing.T) {
	cases := []struct {
		name, repo, bead, qid, choice string
	}{
		{"typical", "factory", "factory-tpu.8", "1", "ok"},
		{"tell me more", "factory", "factory-tpu.8", "12", "more"},
		{"long repo name", strings.Repeat("long-repository-name-", 3), "long-repository-name-abc.12", "99", "stop"},
		{"option letter", "my-very-long-service-repository-name", "my-very-long-service-repository-name-xy.4", "100", "B"},
		{"no question stop", "factory", "factory-tpu.8", "", "stop"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := answerData(c.repo, c.bead, c.qid, c.choice)
			if len(got) > 64 {
				t.Errorf("len(%q) = %d, exceeds Telegram's 64-byte limit", got, len(got))
			}
			parts := strings.Split(got, "|")
			if len(parts) != 5 || parts[0] != "ans" || parts[2] != c.bead || parts[3] != c.qid || parts[4] != c.choice {
				t.Fatalf("answerData = %q (parts %q)", got, parts)
			}
			d := &Dispatcher{Repos: []*Repo{{Name: c.repo}}}
			if r := d.repoByKey(parts[1]); r == nil || r.Name != c.repo {
				t.Errorf("repoByKey(%q) = %v, want %q", parts[1], r, c.repo)
			}
		})
	}
}

// A button from an earlier question on the same bead changes nothing when a
// newer question is open, and tells the lead that question was already
// answered; buttons of the open question work as before.
func TestE2EStaleQuestionButton(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Two questions", "a.txt", "a\n")

	q1 := &contract.Question{
		Proposal: "I'll keep the v1 endpoint.",
		Ask:      "Keep v1?",
		Options: []contract.Option{
			{Choice: "Keep v1", Consequence: "old clients keep working"},
			{Choice: "Drop v1", Consequence: "smaller API"},
		},
		Pick: "A", Why: "old clients use it.",
	}
	rec1 := runrec.Write{Run: "r1", Mode: "new", Outcome: beads.NeedsHuman, Started: time.Now(), Ended: time.Now(), Question: q1}
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, &rec1, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	h.d.escalated(h.ctx, h.r, h.show(id), notify.Decision, rec1.Question, "")
	m1 := h.n.messages()[len(h.n.messages())-1]

	// Open "Tell me more" on Q1 so we also hold Q1's lettered buttons.
	h.tap(m1, "Tell me more")
	m1More := h.n.messages()[len(h.n.messages())-1]

	// Answer Q1 in text (unchanged path), reopening the bead.
	if _, err := Answer(h.ctx, h.r, id, "Keep v1 for now."); err != nil {
		t.Fatal(err)
	}
	if b := h.show(id); b.Status != "open" || b.Has(beads.NeedsHuman) {
		t.Fatalf("after text answer: status %s, labels %v", b.Status, b.Labels)
	}
	// OK on the answered question, before another is asked, changes nothing.
	h.tap(m1, "OK")
	if st, _, _ := pipeline.LoadState(h.show(id)); h.show(id).Status != "open" || st.Answer != "Keep v1 for now." {
		t.Fatalf("OK after the text answer: status %s, answer %q", h.show(id).Status, st.Answer)
	}

	// Later, the bead escalates Q2.
	cur, _, err := pipeline.LoadState(h.show(id))
	if err != nil {
		t.Fatal(err)
	}
	q2 := &contract.Question{
		Proposal: "I'll drop the legacy cache.",
		Ask:      "Drop the legacy cache?",
		Options: []contract.Option{
			{Choice: "Drop cache", Consequence: "simpler code"},
			{Choice: "Keep cache", Consequence: "faster cold start"},
		},
		Pick: "A", Why: "unused.",
	}
	rec2 := runrec.Write{Run: "r2", Mode: "new", Outcome: beads.NeedsHuman, Started: time.Now(), Ended: time.Now(), Question: q2}
	if err := h.d.commit(h.ctx, h.r, id, "r2", cur, &rec2, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	if rec1.Question.ID == "" || rec2.Question.ID == "" || rec1.Question.ID == rec2.Question.ID {
		t.Fatalf("question ids: q1=%q q2=%q, want distinct non-empty ids", rec1.Question.ID, rec2.Question.ID)
	}
	h.d.escalated(h.ctx, h.r, h.show(id), notify.Decision, rec2.Question, "")
	m2 := h.n.messages()[len(h.n.messages())-1]

	stale := []struct {
		name  string
		msg   notify.Message
		label string
	}{
		{"old OK", m1, "OK"},
		{"old Tell me more", m1, "Tell me more"},
		{"old Stop", m1, "Stop"},
		{"old option A", m1More, "A"},
		{"old option B", m1More, "B"},
	}
	for _, c := range stale {
		t.Run(c.name, func(t *testing.T) {
			reply := h.tap(c.msg, c.label)
			if !strings.Contains(reply, "already answered") {
				t.Errorf("reply = %q, want it to say that question was already answered", reply)
			}
			b := h.show(id)
			if b.Status != "blocked" || !b.Has(beads.NeedsHuman) || b.Has(beads.DropRequested) {
				t.Errorf("bead changed after stale %s: status %s, labels %v", c.name, b.Status, b.Labels)
			}
			st, _, _ := pipeline.LoadState(b)
			if st.Question == nil || st.Question.ID != rec2.Question.ID || st.Answer != "Keep v1 for now." {
				t.Errorf("state changed after stale %s: question %+v, answer %q", c.name, st.Question, st.Answer)
			}
		})
	}

	// A button sent before questions had ids changes nothing either.
	if reply := h.tap(notify.Message{Options: []notify.Option{{Label: "OK", Data: "ans|t|" + id + "|ok"}}}, "OK"); !strings.Contains(reply, "older message") {
		t.Errorf("legacy button: reply %q", reply)
	}
	if b := h.show(id); b.Status != "blocked" {
		t.Errorf("legacy button moved the bead: status %s", b.Status)
	}

	// Pressing Q2's own button answers Q2 as before.
	h.tap(m2, "OK")
	b := h.show(id)
	st, _, _ := pipeline.LoadState(b)
	if b.Status != "open" || b.Has(beads.NeedsHuman) || !strings.Contains(st.Answer, "OK: "+q2.Proposal) {
		t.Errorf("after Q2 OK: status %s, labels %v, answer %q", b.Status, b.Labels, st.Answer)
	}
}

// The Stop of an escalation without a question is bound to the bead's latest
// question too: pressed while the bead is back at work, or after a newer
// question, it changes nothing; the Stop of the escalation now open drops.
func TestE2EStaleNoQuestionStop(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("No question", "a.txt", "a\n")
	blocked := beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}
	escalate := func(run string, q *contract.Question) notify.Message {
		t.Helper()
		cur, _, err := pipeline.LoadState(h.show(id))
		if err != nil {
			t.Fatal(err)
		}
		rec := runrec.Write{Run: run, Mode: "new", Outcome: beads.NeedsHuman, Started: time.Now(), Ended: time.Now(), Question: q}
		if err := h.d.commit(h.ctx, h.r, id, run, cur, &rec, blocked); err != nil {
			t.Fatal(err)
		}
		h.d.escalated(h.ctx, h.r, h.show(id), notify.Decision, rec.Question, "")
		return h.n.messages()[len(h.n.messages())-1]
	}
	unchanged := func(what, reply, want, status string) {
		t.Helper()
		if !strings.Contains(reply, want) {
			t.Errorf("%s: reply %q, want %q", what, reply, want)
		}
		if b := h.show(id); b.Status != status || b.Has(beads.DropRequested) {
			t.Errorf("%s: status %s, labels %v", what, b.Status, b.Labels)
		}
	}

	m0 := escalate("r1", nil)
	if _, err := Answer(h.ctx, h.r, id, "Carry on."); err != nil {
		t.Fatal(err)
	}
	unchanged("Stop while back at work", h.tap(m0, "Stop"), "not waiting on you", "open")

	escalate("r2", &contract.Question{Proposal: "I'll split it.", Ask: "Split?",
		Options: []contract.Option{{Choice: "yes", Consequence: "two"}, {Choice: "no", Consequence: "one"}}, Pick: "A", Why: "small"})
	unchanged("Stop after a newer question", h.tap(m0, "Stop"), "already answered", "blocked")

	if reply := h.tap(escalate("r3", nil), "Stop"); !strings.Contains(reply, "drop under way") || !h.show(id).Has(beads.DropRequested) {
		t.Errorf("Stop of the open escalation: reply %q, labels %v", reply, h.show(id).Labels)
	}
}

// Allow on the held-workflow question is one tap: the factory marks the bead
// as changing CI workflows in the same write that reopens it.
func TestE2EWorkflowAllowGrants(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Edit CI", "a.txt", "a\n")
	rec := runrec.Write{Run: "r1", Mode: "new", Outcome: beads.NeedsHuman, Started: time.Now(), Ended: time.Now(),
		Question: pipeline.WorkflowQuestion([]string{".github/workflows/ci.yml"})}
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, &rec, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}
	h.d.escalated(h.ctx, h.r, h.show(id), notify.Decision, rec.Question, "")
	h.tap(h.n.messages()[len(h.n.messages())-1], "Tell me more")
	h.tap(h.n.messages()[len(h.n.messages())-1], "B")
	b := h.show(id)
	if b.Status != "open" || b.Has(beads.NeedsHuman) || !b.Has(pipeline.AllowWorkflows) {
		t.Errorf("after Allow: status %s, labels %v; want open with %s", b.Status, b.Labels, pipeline.AllowWorkflows)
	}
}

// newPlanDispatcher builds a minimal Dispatcher for plan and recoverPlans
// tests that do not need bd.
func newPlanDispatcher(t *testing.T, be agent.Backend) (*Dispatcher, *Repo, *fakeNotifier) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Repo{Models: config.Models{Plan: []string{"claude:opus"}}}
	r := &Repo{Name: "t", Path: dir, Cfg: cfg, BD: &beads.Client{Dir: dir}, Log: events.Open(dir, "t")}
	n := &fakeNotifier{}
	d := New(&config.Global{}, []*Repo{r}, map[string]agent.Backend{"claude": be}, n, nil)
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	return d, r, n
}

// recoverPlans reports every started plan whose marker is still on disk —
// whether its process is still alive (killed through its pid file) or already
// exited and removed its pid file before plan.ended — logs plan.ended, removes
// its marker and pid file, and ignores old unended plans with no marker.
func TestRecoverPlans(t *testing.T) {
	d, r, n := newPlanDispatcher(t, &fakeBackend{})
	ctx := context.Background()
	lostWithPID := runrec.RunPrefix + "plan-20261203T100000Z-aaaaaa"
	lostNoPID := runrec.RunPrefix + "plan-20261203T100500Z-cccccc"
	old := runrec.RunPrefix + "plan-20261101T100000Z-bbbbbb"
	_ = r.Log.Add(events.Event{Run: old, Event: events.PlanStarted, Detail: "add JSON export"})
	_ = r.Log.Add(events.Event{Run: lostWithPID, Event: events.PlanStarted, Detail: "add CSV export"})
	_ = r.Log.Add(events.Event{Run: lostNoPID, Event: events.PlanStarted, Detail: "add TSV export"})
	writeFile(t, planMarkerPath(r, lostWithPID), "")
	writeFile(t, planMarkerPath(r, lostNoPID), "")

	var procDone chan struct{}
	if bin, err := exec.LookPath("sleep"); err == nil {
		cmd := exec.Command(bin, "60")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		procDone = make(chan struct{})
		go func() { _ = cmd.Wait(); close(procDone) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-procDone })
		writeFile(t, pidPath(r, lostWithPID), fmt.Sprintf("%d\nsleep\n", cmd.Process.Pid))
	} else {
		writeFile(t, pidPath(r, lostWithPID), "999999\nclaude\n")
	}

	d.recoverPlans(ctx)
	d.recoverPlans(ctx) // a second start reports nothing more

	ms := n.messages()
	if len(ms) != 2 || !strings.Contains(ms[0].Text, `"add CSV export" was interrupted`) || !strings.Contains(ms[1].Text, `"add TSV export" was interrupted`) {
		t.Fatalf("told the lead:\n%s\nwant messages for the CSV and TSV plans in order", n.texts())
	}
	if procDone != nil {
		select {
		case <-procDone:
		case <-time.After(5 * time.Second):
			t.Error("recoverPlans did not kill the leftover process")
		}
	}
	for _, p := range []string{pidPath(r, lostWithPID), planMarkerPath(r, lostWithPID), planMarkerPath(r, lostNoPID)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", filepath.Base(p), err)
		}
	}
	evs, err := events.Read(events.Path(r.Path))
	if err != nil {
		t.Fatal(err)
	}
	var ended []string
	for _, e := range evs {
		if e.Event == events.PlanEnded {
			ended = append(ended, e.Run)
		}
	}
	if len(ended) != 2 || ended[0] != lostWithPID || ended[1] != lostNoPID {
		t.Errorf("plan.ended %v, want [%s %s]", ended, lostWithPID, lostNoPID)
	}
}

type failingStartBackend struct{ fakeBackend }

func (f *failingStartBackend) Start(context.Context, agent.Spec) (agent.Run, error) {
	return nil, errors.New("boom")
}

// A plan's running marker exists while the plan is in flight and is removed
// after plan.ended on normal end, on Shutdown (stopPlans), and when start fails.
func TestPlanMarkerLifecycle(t *testing.T) {
	ctx := context.Background()

	t.Run("normal end across repair turns", func(t *testing.T) {
		var sawMarker [2]bool
		turns := 0
		be := &fakeBackend{}
		d, r, n := newPlanDispatcher(t, be)
		be.script = func(s agent.Spec) script {
			return func(context.Context, agent.Spec, <-chan struct{}) agentrun.Result {
				runID := strings.TrimSuffix(filepath.Base(s.PIDPath), ".pid")
				_, err := os.Stat(planMarkerPath(r, runID))
				if turns < len(sawMarker) {
					sawMarker[turns] = err == nil
				}
				turns++
				if turns == 1 {
					return agentrun.Result{} // no structured result -> triggers a repair turn
				}
				return agentrun.Result{Err: &agentrun.LimitError{Line: "usage limit", Reset: time.Now().Add(time.Hour)}}
			}
		}
		d.plan(ctx, "add CSV export")
		d.planWG.Wait()
		if turns != 2 || !sawMarker[0] || !sawMarker[1] {
			t.Errorf("turns=%d sawMarker=%v, want 2 turns with marker present on both", turns, sawMarker)
		}
		if files, _ := filepath.Glob(filepath.Join(runsDir(r), "*"+planMarkerExt)); len(files) != 0 {
			t.Errorf("markers left after normal end: %v", files)
		}
		before := len(n.messages())
		d.recoverPlans(ctx)
		if len(n.messages()) != before {
			t.Errorf("recoverPlans reported a plan that ended normally:\n%s", n.texts())
		}
	})

	t.Run("stopped by shutdown", func(t *testing.T) {
		be := &fakeBackend{script: func(agent.Spec) script {
			return func(_ context.Context, _ agent.Spec, killed <-chan struct{}) agentrun.Result {
				<-killed
				return agentrun.Result{Killed: true}
			}
		}}
		d, r, n := newPlanDispatcher(t, be)
		d.plan(ctx, "add CSV export")
		if files, _ := filepath.Glob(filepath.Join(runsDir(r), "*"+planMarkerExt)); len(files) != 1 {
			t.Fatalf("markers while running = %v, want 1", files)
		}
		d.stopPlans()
		if files, _ := filepath.Glob(filepath.Join(runsDir(r), "*"+planMarkerExt)); len(files) != 0 {
			t.Errorf("markers left after stopPlans: %v", files)
		}
		before := len(n.messages())
		d.recoverPlans(ctx)
		if len(n.messages()) != before {
			t.Errorf("recoverPlans reported a plan stopped by Shutdown:\n%s", n.texts())
		}
	})

	t.Run("start failure", func(t *testing.T) {
		d, r, n := newPlanDispatcher(t, &failingStartBackend{})
		d.plan(ctx, "add CSV export")
		if files, _ := filepath.Glob(filepath.Join(runsDir(r), "*"+planMarkerExt)); len(files) != 0 {
			t.Errorf("markers left after failed start: %v", files)
		}
		if !strings.Contains(n.texts(), "Could not start planning: boom") {
			t.Errorf("lead was not told of start failure:\n%s", n.texts())
		}
	})
}
