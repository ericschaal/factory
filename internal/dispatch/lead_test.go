package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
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

// Picking an implement escalation's then:close option requests a drop with a
// comment instead of reopening the bead, so no new implement run starts.
func TestE2EChooseCloseOption(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Already on main", "a.txt", "a\n")
	q := &contract.Question{
		Proposal: "I'll close the bead because main already has this change.",
		Ask:      "Main already has this change. Close the bead?",
		Options: []contract.Option{
			{Choice: "Keep it open and add a test", Consequence: "a new implement run starts"},
			{Choice: "Close the bead; nothing to build", Consequence: "the bead is dropped", Then: contract.ThenClose},
		},
		Pick: "B", Why: "the change is already on main.",
	}
	rec := runrec.Write{Run: "r1", Mode: "new", Outcome: beads.NeedsHuman, Started: time.Now(), Ended: time.Now(), Question: q}
	if err := h.d.commit(h.ctx, h.r, id, "r1", pipeline.State{}, &rec, beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}}); err != nil {
		t.Fatal(err)
	}

	step, msg, err := Choose(h.ctx, h.r, id, rec.Question.ID, "B")
	if err != nil {
		t.Fatal(err)
	}
	if step != pipeline.ChoiceClose || !strings.Contains(msg, "drop requested") {
		t.Errorf("Choose = (%v, %q), want ChoiceClose with drop requested", step, msg)
	}
	b := h.show(id)
	if b.Status == "open" || !b.Has(beads.DropRequested) {
		t.Fatalf("after Choose B: status %s, labels %v; want not open with %s", b.Status, b.Labels, beads.DropRequested)
	}
	if st, _, err := pipeline.LoadState(b); err != nil || st.Answer != "" {
		t.Errorf("state after Choose B: answer %q (err %v), want empty", st.Answer, err)
	}
	comments, err := h.bd.Comments(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	const wantComment = "The lead closed it: Close the bead; nothing to build"
	found := false
	for _, c := range comments {
		if c.Text == wantComment {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("comments = %+v, want %q", comments, wantComment)
	}

	// On the next tick, the dispatcher drops the bead and starts no implement run.
	h.tick()
	if b := h.show(id); b.Status != "closed" {
		t.Errorf("after tick: status %s, want closed", b.Status)
	}
	if n := len(h.be.specs); n != 0 {
		t.Errorf("%d agent run(s) started, want 0", n)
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

// A new Telegram message is not planned: planning is in the terminal, and
// the lead is told so rather than left without a reply.
func TestFreeTextPointsToFactoryPlan(t *testing.T) {
	h := newHarness(t, 0, false)
	h.d.HandleReply(h.ctx, notify.Reply{Text: "add CSV export"})
	if !strings.Contains(h.n.texts(), "factory plan") {
		t.Errorf("reply: %q", h.n.texts())
	}
	if n := len(h.be.specs); n != 0 {
		t.Errorf("%d runs started", n)
	}
}

// Take it over on a held bead with no stage keeps it blocked, off the
// lead's list, and confirms the take-over.
func TestE2ETakeOverWithoutStage(t *testing.T) {
	h := newHarness(t, 0, false)
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Title: "Held in the Backlog", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	q := contract.Question{ID: "q1", Proposal: "I'll go on.", Ask: "Go on?", Pick: "A", Why: "it is close",
		Options: []contract.Option{{Choice: "Go on", Consequence: "it goes on"}, {Choice: "Take it over", Consequence: "it is yours", Lead: contract.LeadTakes}}}
	held := beads.Update{Status: beads.StatusBlocked, Add: []string{beads.NeedsHuman}, State: pipeline.State{V: pipeline.StateVersion, Question: &q}}
	if err := h.bd.Update(h.ctx, id, "eric", held); err != nil {
		t.Fatal(err)
	}
	s, err := h.r.state(h.ctx, h.show(id))
	if err != nil {
		t.Fatal(err)
	}
	step, msg, err := Choose(h.ctx, h.r, id, s.QuestionID(), "B")
	if err != nil || step != pipeline.ChoiceHold || !strings.Contains(msg, "is yours") {
		t.Fatalf("Take it over: step %v, %q, %v; want the take-over confirmed", step, msg, err)
	}
	if b := h.show(id); b.Status != beads.StatusBlocked || b.Has(beads.NeedsHuman) {
		t.Errorf("taken over: %s %v; want blocked, without needs-human", b.Status, b.Labels)
	}
}

// A Backlog bead the lead took over (blocked, no stage, no hold) still takes
// their Not now and their Request replan.
func TestE2ETakenOverBacklogBeadLaterAndReplan(t *testing.T) {
	for _, tc := range []struct {
		name string
		move func(h *harness, id string) (string, error)
		ok   func(b *beads.Bead) bool
		want string
	}{
		{"not now", func(h *harness, id string) (string, error) {
			return BoardRepo(h.r).Later(h.ctx, id, pipeline.Hash(h.show(id)))
		}, func(b *beads.Bead) bool { return b.Status == beads.StatusDeferred && b.Has(beads.SetAside) }, "is set for later"},
		{"request replan", func(h *harness, id string) (string, error) {
			return RequestReplan(h.ctx, h.r, id, pipeline.Hash(h.show(id)), nil, "")
		}, func(b *beads.Bead) bool { return b.Has(beads.Replan) && !b.Has(beads.SetAside) }, "went to the planner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 0, false)
			id, err := h.bd.File(h.ctx, "eric", beads.Spec{Title: "Taken over in the Backlog", Type: "task", Description: "why", Priority: 2})
			if err != nil {
				t.Fatal(err)
			}
			q := contract.Question{ID: "q1", Proposal: "I'll go on.", Ask: "Go on?", Pick: "A", Why: "it is close",
				Options: []contract.Option{{Choice: "Go on", Consequence: "it goes on"}, {Choice: "Take it over", Consequence: "it is yours", Lead: contract.LeadTakes}}}
			held := beads.Update{Status: beads.StatusBlocked, Add: []string{beads.NeedsHuman}, State: pipeline.State{V: pipeline.StateVersion, Question: &q}}
			if err := h.bd.Update(h.ctx, id, "eric", held); err != nil {
				t.Fatal(err)
			}
			s, err := h.r.state(h.ctx, h.show(id))
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := Choose(h.ctx, h.r, id, s.QuestionID(), "B"); err != nil {
				t.Fatal(err)
			}
			if b := h.show(id); b.Status != beads.StatusBlocked || b.Has(beads.NeedsHuman) || b.Stage() != "" {
				t.Fatalf("taken over: %s %v; want blocked, no hold, no stage", b.Status, b.Labels)
			}
			msg, err := tc.move(h, id)
			if err != nil || !strings.Contains(msg, tc.want) {
				t.Fatalf("%q, %v; want the move confirmed with %q", msg, err, tc.want)
			}
			if b := h.show(id); !tc.ok(b) {
				t.Errorf("after the move: %s %v", b.Status, b.Labels)
			}
		})
	}
}

type failingAnswerUpdate struct {
	beadStore
	err error
}

func (s failingAnswerUpdate) Update(context.Context, string, string, beads.Update) error {
	return s.err
}

func TestAnsweredFailedUpdate(t *testing.T) {
	updateErr := errors.New("database unavailable")
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "bead moved on", err: beads.ErrGuard, want: "not waiting on you any more: answered already?"},
		{name: "update error", err: updateErr, want: updateErr.Error()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := &Repo{Path: dir, BD: failingAnswerUpdate{err: c.err}, Log: events.Open(dir, "demo")}
			b := &beads.Bead{ID: "demo-1"}
			if err := r.Log.Add(events.Event{Bead: b.ID, Event: events.Escalated, Detail: "Which option?"}); err != nil {
				t.Fatal(err)
			}
			u := beads.Update{IfStatus: beads.StatusBlocked, Status: beads.StatusOpen}
			err := answered(t.Context(), r, b, pipeline.State{}, u, "Go with A")
			if err == nil || err.Error() != c.want {
				t.Fatalf("answered error = %v, want %q", err, c.want)
			}
			if errors.Is(c.err, updateErr) && !errors.Is(err, updateErr) {
				t.Errorf("answered did not return the original update error: %v", err)
			}
			history, err := r.answers(b.ID, pipeline.State{})
			if err != nil {
				t.Fatal(err)
			}
			if len(history) != 0 {
				t.Errorf("answer history includes failed update: %+v", history)
			}
			evs, err := events.ReadBead(events.Path(dir), b.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != 1 || evs[0].Event != events.Escalated {
				t.Errorf("want only the escalation, got %+v", evs)
			}
		})
	}
}

type interruptedAnswerUpdate struct{ beadStore }

func (interruptedAnswerUpdate) Update(context.Context, string, string, beads.Update) error {
	panic("interrupted before the bead update")
}

func TestInterruptedAnswerDoesNotReachTheNextProcess(t *testing.T) {
	dir := t.TempDir()
	r := &Repo{Path: dir, BD: interruptedAnswerUpdate{}, Log: events.Open(dir, "demo")}
	b := &beads.Bead{ID: "demo-1"}
	u := beads.Update{IfStatus: beads.StatusBlocked, Status: beads.StatusOpen}
	func() {
		defer func() {
			if got := recover(); got != "interrupted before the bead update" {
				t.Fatalf("interrupted write returned %v", got)
			}
		}()
		_ = answered(t.Context(), r, b, pipeline.State{}, u, "Go with A")
	}()
	restarted := &Repo{Path: dir}
	got, err := restarted.answers(b.ID, pipeline.State{})
	if err != nil || len(got) > 0 {
		t.Errorf("after interruption, answer history = %+v, %v", got, err)
	}
}

type recordingAnswerUpdate struct {
	beadStore
	update beads.Update
}

func (s *recordingAnswerUpdate) Update(_ context.Context, _, _ string, u beads.Update) error {
	s.update = u
	return nil
}

func (*recordingAnswerUpdate) Comment(context.Context, string, string, string) error {
	return nil
}

func TestFirstAnswerMigratesLegacyHistory(t *testing.T) {
	dir := t.TempDir()
	bd := &recordingAnswerUpdate{}
	r := &Repo{Path: dir, BD: bd, Log: events.Open(dir, "demo")}
	b := &beads.Bead{ID: "demo-1"}
	legacy := events.Event{Bead: b.ID, Event: events.Answered, Text: "Keep it small."}
	if err := r.Log.Add(legacy); err != nil {
		t.Fatal(err)
	}
	s := pipeline.State{Question: &contract.Question{ID: "2", Ask: "Use CSV?"}}
	u := beads.Update{IfStatus: beads.StatusBlocked, Status: beads.StatusOpen}
	if err := answered(t.Context(), r, b, s, u, "Yes."); err != nil {
		t.Fatal(err)
	}
	got, ok := bd.update.State.(pipeline.State)
	if !ok || bd.update.Status != beads.StatusOpen || len(got.Answers) != 2 {
		t.Fatalf("want history in the guarded reopen, got %+v", bd.update)
	}
	if got.Answers[0].Text != legacy.Text || got.Answers[1].Text != "Yes." || got.Answers[1].Question != s.Question.Ask {
		t.Errorf("answers = %+v, want the legacy decision followed by the new answer", got.Answers)
	}
}
