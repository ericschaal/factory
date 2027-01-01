package dispatch

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestHandleReplyIgnoresEmptyText(t *testing.T) {
	d := &Dispatcher{}
	for _, text := range []string{"", " \t\n"} {
		d.HandleReply(t.Context(), notify.Reply{Text: text})
	}
}

func TestPauseMalformedControl(t *testing.T) {
	t.Parallel()
	const malformed = "{broken"
	for _, tc := range []struct {
		name string
		on   bool
	}{
		{"pause", true},
		{"resume", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			if err := os.WriteFile(string(ctrl), []byte(malformed), 0o644); err != nil {
				t.Fatal(err)
			}
			r := NewRepo(filepath.Join(t.TempDir(), "sample"), nil)

			msg, err := Pause(ctrl, []*Repo{r}, tc.on)
			if err == nil {
				t.Fatalf("Pause(%v) = (%q, nil), want error", tc.on, msg)
			}
			if msg != "" {
				t.Errorf("Pause(%v) msg = %q, want empty", tc.on, msg)
			}
			got, readErr := os.ReadFile(string(ctrl))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(got) != malformed {
				t.Errorf("control file = %q, want untouched %q", string(got), malformed)
			}
			evs, evErr := r.Log.Read()
			if evErr != nil {
				t.Fatal(evErr)
			}
			if len(evs) != 0 {
				t.Errorf("recorded events = %+v, want none", evs)
			}
		})
	}
}

func TestHandleReplyPauseAndResume(t *testing.T) {
	t.Parallel()
	const malformed = "{broken"
	for _, tc := range []struct {
		name       string
		cmd        string
		initial    string
		wantFail   string
		wantOK     string
		wantPaused bool
		wantWake   bool
	}{
		{
			name:       "pause",
			cmd:        "/pause",
			initial:    `{"paused":false}`,
			wantFail:   "Could not pause: ",
			wantOK:     "Paused: no new runs. Running agents finish their current bead.",
			wantPaused: true,
			wantWake:   false,
		},
		{
			name:       "resume",
			cmd:        "/resume",
			initial:    `{"paused":true}`,
			wantFail:   "Could not resume: ",
			wantOK:     "Resumed: new runs start again.",
			wantPaused: false,
			wantWake:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := NewRepo(filepath.Join(t.TempDir(), "sample"), nil)
			n := &fakeNotifier{}
			d := New(&config.Global{}, []*Repo{r}, nil, n, nil)
			d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
			if err := os.WriteFile(string(d.Control), []byte(malformed), 0o644); err != nil {
				t.Fatal(err)
			}

			d.HandleReply(t.Context(), notify.Reply{Text: tc.cmd})
			msgs := n.messages()
			if len(msgs) != 1 {
				t.Fatalf("after failed %s: %d replies, want 1", tc.cmd, len(msgs))
			}
			if !strings.HasPrefix(msgs[0].Text, tc.wantFail) || !strings.Contains(msgs[0].Text, string(d.Control)) || !strings.Contains(msgs[0].Text, "invalid character") {
				t.Errorf("failed %s reply = %q, want prefix %q with control-file cause", tc.cmd, msgs[0].Text, tc.wantFail)
			}
			if len(d.tickNow) != 0 {
				t.Errorf("failed %s woke dispatcher, want no wake", tc.cmd)
			}

			if err := os.WriteFile(string(d.Control), []byte(tc.initial), 0o644); err != nil {
				t.Fatal(err)
			}
			d.HandleReply(t.Context(), notify.Reply{Text: tc.cmd})
			msgs = n.messages()
			if len(msgs) != 2 {
				t.Fatalf("after successful %s: %d replies, want 2", tc.cmd, len(msgs))
			}
			if msgs[1].Text != tc.wantOK {
				t.Errorf("successful %s reply = %q, want %q", tc.cmd, msgs[1].Text, tc.wantOK)
			}
			if got := len(d.tickNow) == 1; got != tc.wantWake {
				t.Errorf("successful %s woke dispatcher = %v, want %v", tc.cmd, got, tc.wantWake)
			}
			c, err := d.Control.Load()
			if err != nil {
				t.Fatal(err)
			}
			if c.Paused != tc.wantPaused {
				t.Errorf("after %s: paused = %v, want %v", tc.cmd, c.Paused, tc.wantPaused)
			}
		})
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

	before := h.show(id)
	retired := []struct {
		name, data string
	}{
		{"retired plan", "plan|r1|go"},
		{"answer without question ID", "ans|" + h.r.Name + "|" + id + "|ok"},
	}
	for _, c := range retired {
		t.Run(c.name, func(t *testing.T) {
			n := len(h.n.messages())
			h.d.HandleReply(h.ctx, notify.Reply{Data: c.data})
			if got := len(h.n.messages()) - n; got != 0 {
				t.Errorf("got %d replies, want none", got)
			}
			b := h.show(id)
			if b.Status != before.Status || !slices.Equal(b.Labels, before.Labels) {
				t.Errorf("status %s, labels %v, want %s, %v", b.Status, b.Labels, before.Status, before.Labels)
			}
			st, _, err := pipeline.LoadState(b)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(st.Question, rec2.Question) || st.Answer != "Keep v1 for now." {
				t.Errorf("state changed: question %+v, answer %q", st.Question, st.Answer)
			}
		})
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

	const wantComment = "The lead closed it: Close the bead; nothing to build"
	closeComments := func() int {
		t.Helper()
		comments, err := h.bd.Comments(h.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, c := range comments {
			if c.Text == wantComment {
				n++
			}
		}
		return n
	}

	// While a merge or another drop holds the bead, the choice is refused
	// and leaves no trace.
	lock, err := h.r.tryMergeDrop(id)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = Choose(h.ctx, h.r, id, rec.Question.ID, "B")
	if closeErr := lock.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err == nil || !strings.Contains(err.Error(), "a merge or another drop is in progress") {
		t.Fatalf("Choose under the merge/drop lock: err %v, want the lock error", err)
	}
	if b := h.show(id); b.Status != beads.StatusBlocked || !b.Has(beads.NeedsHuman) || b.Has(beads.DropRequested) {
		t.Fatalf("after the refused Choose: status %s, labels %v; want still waiting with no %s", b.Status, b.Labels, beads.DropRequested)
	}
	if n := closeComments(); n != 0 {
		t.Fatalf("after the refused Choose: %d close comment(s), want 0", n)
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
	if n := closeComments(); n != 1 {
		t.Errorf("after Choose B: %d close comment(s), want 1", n)
	}

	// A second press before the dispatcher drops the bead records nothing new.
	step, msg, err = Choose(h.ctx, h.r, id, rec.Question.ID, "B")
	if err != nil {
		t.Fatal(err)
	}
	if step != pipeline.ChoiceClose || !strings.Contains(msg, "drop requested") {
		t.Errorf("second Choose = (%v, %q), want ChoiceClose with drop requested", step, msg)
	}
	if n := closeComments(); n != 1 {
		t.Errorf("after the second Choose B: %d close comment(s), want 1", n)
	}

	// On the next tick, the dispatcher drops the bead and starts no implement run.
	h.tick()
	if b := h.show(id); b.Status != "closed" {
		t.Errorf("after tick: status %s, want closed", b.Status)
	}
	if n := len(h.be.specs); n != 0 {
		t.Errorf("%d agent run(s) started, want 0", n)
	}

	// A close choice that finds the bead closed replies as Drop does.
	msg, err = closeChoice(h.ctx, h.r, id, "", "Close the bead; nothing to build")
	if err != nil {
		t.Fatal(err)
	}
	if want := notify.Tag(h.r.Name, id) + " is already dropped."; msg != want {
		t.Errorf("closeChoice on the dropped bead = %q, want %q", msg, want)
	}
	if n := closeComments(); n != 1 {
		t.Errorf("after closeChoice on the dropped bead: %d close comment(s), want 1", n)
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
	id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Held in the Backlog", Type: "task", Description: "why", Priority: 2})
	if err != nil {
		t.Fatal(err)
	}
	q := contract.Question{ID: "q1", Proposal: "I'll go on.", Ask: "Go on?", Pick: "A", Why: "it is close",
		Options: []contract.Option{{Choice: "Go on", Consequence: "it goes on"}, {Choice: "Take it over", Consequence: "it is yours", Lead: contract.LeadTakes}}}
	held := beads.Update{Status: beads.StatusBlocked, Add: []string{beads.NeedsHuman}, State: pipeline.State{V: pipeline.StateVersion, Question: &q}}
	if err := h.bd.Update(h.ctx, id, "eric", held); err != nil {
		t.Fatal(err)
	}
	s, _, err := pipeline.LoadState(h.show(id))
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
			id, err := h.bd.File(h.ctx, "eric", beads.Spec{Source: beadtype.Planned, Title: "Taken over in the Backlog", Type: "task", Description: "why", Priority: 2})
			if err != nil {
				t.Fatal(err)
			}
			q := contract.Question{ID: "q1", Proposal: "I'll go on.", Ask: "Go on?", Pick: "A", Why: "it is close",
				Options: []contract.Option{{Choice: "Go on", Consequence: "it goes on"}, {Choice: "Take it over", Consequence: "it is yours", Lead: contract.LeadTakes}}}
			held := beads.Update{Status: beads.StatusBlocked, Add: []string{beads.NeedsHuman}, State: pipeline.State{V: pipeline.StateVersion, Question: &q}}
			if err := h.bd.Update(h.ctx, id, "eric", held); err != nil {
				t.Fatal(err)
			}
			s, _, err := pipeline.LoadState(h.show(id))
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
