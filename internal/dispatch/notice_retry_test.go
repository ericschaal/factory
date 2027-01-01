package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

var errOutage = &notify.RetryableError{Err: errors.New("telegram sendMessage: connection refused")}

// retryEnv is a dispatcher with no repos to tick, so a Tick does nothing
// but its own upkeep and the retry of waiting notices.
func retryEnv(t *testing.T) (*Dispatcher, *fakeNotifier, *fakeClock, *lockedBuffer) {
	t.Helper()
	n, out := &fakeNotifier{}, &lockedBuffer{}
	d := New(&config.Global{}, nil, nil, n, out)
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	clock := newFakeClock(time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC))
	d.SetNow(clock.Now)
	return d, n, clock, out
}

func texts(ms []notify.Message) []string {
	var s []string
	for _, m := range ms {
		s = append(s, m.Text)
	}
	return s
}

// A one-time notice and an escalation whose sends fail temporarily reach the
// lead on a later tick, as they were, and the retry records nothing and
// moves no bead.
func TestTickRetriesNoticesAfterTemporaryFailure(t *testing.T) {
	d, r, ws, n, bdCalls := applyEnv(t, "exit 0")
	d.Control = config.ControlFile(filepath.Join(t.TempDir(), "state.json"))
	clock := newFakeClock(d.Now())
	d.SetNow(clock.Now)
	n.failWith(errOutage)

	ctx := context.Background()
	ev := events.Event{Bead: "b-2", Title: "Task", Event: events.ReadyToMerge, Detail: "sha1"}
	once := notify.Notice{Kind: notify.ReadyToMerge, Repo: r.Name, Bead: "b-2", Title: "Task", Line: "Ready."}
	d.noticeOnce(ctx, r, ev, once)

	// A second reshape escalates: it blocks the bead and asks the lead.
	if err := ws.Make(ctx, beadWS(r, "b-1")); err != nil {
		t.Fatal(err)
	}
	lr := &liveRun{id: "factory-r2", repo: r,
		bead: &beads.Bead{ID: "b-1", Title: "Stale spec", Status: beads.StatusInProgress, Assignee: "factory-r2",
			Labels: []string{beads.StageImplement, pipeline.Refined}},
		start:   pipeline.Start{Skill: runrec.SkillImplement, Mode: contract.ModeNew, Model: "claude:sonnet"},
		started: d.Now().Add(-time.Minute)}
	j := &implementJob{In: contract.ImplementInput{Mode: contract.ModeNew, Bead: contract.Bead{ID: "b-1"}},
		out: contract.Implement{Outcome: contract.Outcome{Kind: contract.OutcomeReshape, Reshape: "again stale"}}}
	if err := j.apply(ctx, d, lr, lr.bead, pipeline.State{Reshaped: "stale"}); err != nil {
		t.Fatal(err)
	}
	if !r.Log.SeenEvent("b-1", events.Escalated) {
		t.Fatal("the second reshape did not escalate")
	}
	if got := n.messages(); len(got) != 0 {
		t.Fatalf("sent %d messages during the outage, want 0", len(got))
	}

	recorded := func() (evs []events.Event, calls string) {
		t.Helper()
		evs, err := events.Read(events.Path(r.Path))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(bdCalls)
		if err != nil {
			t.Fatal(err)
		}
		return evs, string(b)
	}
	evsBefore, callsBefore := recorded()

	// The ticks below have no repo to observe, so any event or bd call they
	// add comes from the retry.
	d.Repos = nil
	clock.Add(pipeline.NoticeRetrySpacing)
	d.Tick(ctx)
	if got := n.messages(); len(got) != 0 {
		t.Fatalf("sent %d messages while the outage lasts, want 0", len(got))
	}
	n.failWith(nil)
	clock.Add(pipeline.NoticeRetrySpacing)
	d.Tick(ctx)

	got := n.messages()
	if len(got) != 2 {
		t.Fatalf("delivered %d messages after recovery, want 2: %q", len(got), texts(got))
	}
	if want := once.Message(); !reflect.DeepEqual(got[0], want) {
		t.Errorf("one-time notice = %+v, want %+v", got[0], want)
	}
	esc := got[1]
	if !strings.Contains(esc.Text, "Stale spec") || esc.Thread != notify.Tag(r.Name, "b-1") {
		t.Errorf("escalation = %+v, want the one about b-1", esc)
	}
	var labels []string
	for _, o := range esc.Options {
		labels = append(labels, o.Label)
		if !strings.Contains(o.Data, "b-1") {
			t.Errorf("button %q data %q does not name the bead", o.Label, o.Data)
		}
	}
	if len(labels) == 0 || labels[len(labels)-1] == "" || !n.hasButton("Stop") {
		t.Errorf("escalation buttons = %v, want them kept with Stop among them", labels)
	}
	evsAfter, callsAfter := recorded()
	if !reflect.DeepEqual(evsAfter, evsBefore) {
		t.Errorf("the retry changed the events:\nbefore %+v\nafter  %+v", evsBefore, evsAfter)
	}
	if callsAfter != callsBefore {
		t.Errorf("the retry called bd:\nbefore %q\nafter  %q", callsBefore, callsAfter)
	}

	// Nothing waits any more: another tick sends nothing again.
	clock.Add(pipeline.NoticeRetrySpacing)
	d.Tick(ctx)
	if got := n.messages(); len(got) != 2 {
		t.Errorf("a later tick sent again: %d messages, want 2", len(got))
	}
}

func TestNoticeRetryOrderAndSpacing(t *testing.T) {
	d, n, clock, out := retryEnv(t)
	ctx := context.Background()
	var tried []string
	var failure error = errOutage
	n.mu.Lock()
	n.fail = func(m notify.Message) error {
		tried = append(tried, m.Text)
		return failure
	}
	n.mu.Unlock()
	setFailure := func(err error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		failure = err
	}
	attempts := func() []string {
		n.mu.Lock()
		defer n.mu.Unlock()
		got := tried
		tried = nil
		return got
	}

	d.send(ctx, notify.Message{Text: "one"})
	d.send(ctx, notify.Message{Text: "two"})
	d.send(ctx, notify.Message{Text: "three"})
	if got := attempts(); !reflect.DeepEqual(got, []string{"one"}) {
		t.Fatalf("tried %q, want only the first: later messages wait behind it", got)
	}

	d.Tick(ctx)
	clock.Add(pipeline.NoticeRetrySpacing - time.Second)
	d.Tick(ctx)
	if got := attempts(); got != nil {
		t.Fatalf("tried %q before the retry spacing passed", got)
	}

	// A failed retry tries the head alone, then waits as long as the
	// channel asks when that is longer than the spacing.
	const asked = 5 * time.Minute
	setFailure(&notify.RetryableError{Err: errors.New("too many requests"), After: asked})
	clock.Add(time.Second)
	d.Tick(ctx)
	if got := attempts(); !reflect.DeepEqual(got, []string{"one"}) {
		t.Fatalf("tried %q, want the head alone", got)
	}
	setFailure(nil)
	clock.Add(asked - time.Second)
	d.Tick(ctx)
	if got := attempts(); got != nil {
		t.Fatalf("tried %q before the delay the channel asked for passed", got)
	}
	if got := n.messages(); len(got) != 0 {
		t.Fatalf("delivered %q early", texts(got))
	}

	clock.Add(time.Second)
	d.Tick(ctx)
	if got, want := texts(n.messages()), []string{"one", "two", "three"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("delivered %q, want %q", got, want)
	}
	if strings.Contains(out.String(), "dropped") || strings.Contains(out.String(), "gave up") {
		t.Errorf("log reports a lost message:\n%s", out)
	}

	// With nothing waiting, a message goes out at once again.
	d.send(ctx, notify.Message{Text: "four"})
	if got := texts(n.messages()); len(got) != 4 || got[3] != "four" {
		t.Errorf("delivered %q, want four sent directly", got)
	}
}

func TestNoticeRetryPerTickLimit(t *testing.T) {
	d, n, clock, _ := retryEnv(t)
	ctx := context.Background()
	n.failWith(errOutage)
	const total = pipeline.NoticeRetryPerTick + 3
	for i := range total {
		d.send(ctx, notify.Message{Text: fmt.Sprint(i)})
	}
	n.failWith(nil)
	clock.Add(pipeline.NoticeRetrySpacing)
	d.Tick(ctx)
	if got := len(n.messages()); got != pipeline.NoticeRetryPerTick {
		t.Fatalf("one tick delivered %d, want %d", got, pipeline.NoticeRetryPerTick)
	}
	d.Tick(ctx)
	got := texts(n.messages())
	if len(got) != total {
		t.Fatalf("two ticks delivered %d, want %d", len(got), total)
	}
	for i, text := range got {
		if text != fmt.Sprint(i) {
			t.Fatalf("delivered %q, want queue order", got)
		}
	}
}

func TestNoticeRetryCapacity(t *testing.T) {
	d, n, clock, out := retryEnv(t)
	ctx := context.Background()
	n.failWith(errOutage)
	for i := range pipeline.NoticeRetryCapacity {
		d.send(ctx, notify.Message{Text: fmt.Sprintf("held %d", i)})
	}
	if strings.Contains(out.String(), "dropped") {
		t.Fatalf("dropped a message under capacity:\n%s", out)
	}
	d.send(ctx, notify.Message{Text: "one too many"})
	if want := fmt.Sprintf("notify: dropped, %d messages already wait for another try: one too many", pipeline.NoticeRetryCapacity); !strings.Contains(out.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, out)
	}

	n.failWith(nil)
	clock.Add(pipeline.NoticeRetrySpacing)
	for range pipeline.NoticeRetryCapacity/pipeline.NoticeRetryPerTick + 1 {
		d.Tick(ctx)
	}
	got := texts(n.messages())
	if len(got) != pipeline.NoticeRetryCapacity {
		t.Fatalf("delivered %d, want the %d held", len(got), pipeline.NoticeRetryCapacity)
	}
	for _, text := range got {
		if text == "one too many" {
			t.Error("the message over capacity was delivered")
		}
	}
}

func TestNoticeRetryExpiry(t *testing.T) {
	d, n, clock, out := retryEnv(t)
	ctx := context.Background()
	n.failWith(errOutage)
	d.send(ctx, notify.Message{Text: "old news"})
	clock.Add(pipeline.NoticeRetryMaxAge - pipeline.NoticeRetrySpacing)
	d.send(ctx, notify.Message{Text: "fresh news"})

	n.failWith(nil)
	clock.Add(pipeline.NoticeRetrySpacing)
	d.Tick(ctx)
	if got, want := texts(n.messages()), []string{"fresh news"}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
	if want := "notify: gave up after 1h0m0s: old news"; !strings.Contains(out.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, out)
	}
	if strings.Contains(out.String(), "fresh news") {
		t.Errorf("log reports the delivered message as lost:\n%s", out)
	}
}

// Only a retryable failure waits for another try: any other is logged and
// the message dropped, on a first send and on a retry alike.
func TestNoticePermanentFailureIsNotRetried(t *testing.T) {
	d, n, clock, out := retryEnv(t)
	ctx := context.Background()
	rejected := errors.New("telegram sendMessage: bad request, chat not found")
	saved := errors.New("sent, but its thread was not saved: disk full")

	for _, err := range []error{rejected, saved} {
		n.failWith(err)
		d.send(ctx, notify.Message{Text: "lost"})
		if !strings.Contains(out.String(), "notify: "+err.Error()) {
			t.Errorf("log lacks %q:\n%s", err, out)
		}
	}
	n.failWith(nil)
	clock.Add(pipeline.NoticeRetrySpacing)
	d.Tick(ctx)
	if got := n.messages(); len(got) != 0 {
		t.Fatalf("resent %q after a failure that is not retryable", texts(got))
	}

	// A waiting message that a retry finds rejected is dropped, and the
	// one behind it still goes out.
	n.failWith(errOutage)
	d.send(ctx, notify.Message{Text: "rejected later"})
	d.send(ctx, notify.Message{Text: "behind"})
	n.mu.Lock()
	n.fail = func(m notify.Message) error {
		if m.Text == "rejected later" {
			return rejected
		}
		return nil
	}
	n.mu.Unlock()
	clock.Add(pipeline.NoticeRetrySpacing)
	d.Tick(ctx)
	d.Tick(ctx)
	if got, want := texts(n.messages()), []string{"behind"}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
}

// Background sends and ticks share the waiting notices: under the race
// detector, with the channel failing on and off, every message is delivered
// once or reported lost, and none twice.
func TestNoticeRetryConcurrentSendsAndTicks(t *testing.T) {
	d, n, clock, out := retryEnv(t)
	ctx := context.Background()
	const senders, each = 8, 20
	var calls int
	n.mu.Lock()
	n.fail = func(notify.Message) error {
		calls++
		if calls%3 == 0 {
			return errOutage
		}
		return nil
	}
	n.mu.Unlock()

	var sending sync.WaitGroup
	for s := range senders {
		sending.Go(func() {
			for i := range each {
				d.send(ctx, notify.Message{Text: fmt.Sprintf("m-%d-%d", s, i)})
			}
		})
	}
	stop := make(chan struct{})
	// One goroutine ticks, as Run does; the other drains beside it, which
	// the queue must also survive.
	var ticking sync.WaitGroup
	for _, drain := range []func(context.Context){d.Tick, d.retryNotices} {
		ticking.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					clock.Add(pipeline.NoticeRetrySpacing)
					drain(ctx)
				}
			}
		})
	}
	sending.Wait()
	close(stop)
	ticking.Wait()

	n.failWith(nil)
	for range senders * each {
		clock.Add(pipeline.NoticeRetrySpacing)
		d.Tick(ctx)
	}
	seen := map[string]int{}
	for _, m := range n.messages() {
		seen[m.Text]++
	}
	log := out.String()
	for s := range senders {
		for i := range each {
			text := fmt.Sprintf("m-%d-%d", s, i)
			lost := strings.Contains(log, ": "+text+"\n")
			switch got := seen[text]; {
			case got > 1:
				t.Errorf("%s delivered %d times", text, got)
			case got == 0 && !lost:
				t.Errorf("%s neither delivered nor reported lost", text)
			case got == 1 && lost:
				t.Errorf("%s delivered and reported lost", text)
			}
		}
	}
}

// When every waiting message expires before the delay the channel asked for
// ends, a new message still waits for that delay instead of going out at
// once into the same refusal.
func TestNoticeWaitsForRetryDelayAfterQueueExpires(t *testing.T) {
	d, n, clock, out := retryEnv(t)
	ctx := context.Background()
	n.failWith(errOutage)
	d.send(ctx, notify.Message{Text: "old news"})

	// A retry halfway through the message's life is told to wait longer
	// than the message has left.
	const asked = 45 * time.Minute
	n.failWith(&notify.RetryableError{Err: errors.New("too many requests"), After: asked})
	clock.Add(pipeline.NoticeRetryMaxAge / 2)
	d.Tick(ctx)
	n.failWith(nil)
	clock.Add(pipeline.NoticeRetryMaxAge / 2)
	d.Tick(ctx)
	if want := "notify: gave up after 1h0m0s: old news"; !strings.Contains(out.String(), want) {
		t.Fatalf("log lacks %q:\n%s", want, out)
	}

	d.send(ctx, notify.Message{Text: "fresh news"})
	d.Tick(ctx)
	clock.Add(asked - pipeline.NoticeRetryMaxAge/2 - time.Second)
	d.Tick(ctx)
	if got := n.messages(); len(got) != 0 {
		t.Fatalf("delivered %q before the delay the channel asked for passed", texts(got))
	}
	clock.Add(time.Second)
	d.Tick(ctx)
	if got, want := texts(n.messages()), []string{"fresh news"}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
	if strings.Contains(out.String(), "fresh news") {
		t.Errorf("log reports the delivered message as lost:\n%s", out)
	}
}

// A fresh message that arrives at a queue full of expired ones, before any
// tick gave them up, takes their place: each expiry is logged and the fresh
// message is delivered.
func TestNoticeFreshMessageReplacesExpiredFullQueue(t *testing.T) {
	for _, tt := range []struct {
		name      string
		recovered bool
	}{
		{"channel recovered", true},
		{"channel still failing", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, n, clock, out := retryEnv(t)
			ctx := context.Background()
			n.failWith(errOutage)
			for i := range pipeline.NoticeRetryCapacity {
				d.send(ctx, notify.Message{Text: fmt.Sprintf("held %d", i)})
			}
			clock.Add(pipeline.NoticeRetryMaxAge)
			if tt.recovered {
				n.failWith(nil)
			}
			d.send(ctx, notify.Message{Text: "fresh escalation"})

			log := out.String()
			if got := strings.Count(log, "notify: gave up after 1h0m0s: held "); got != pipeline.NoticeRetryCapacity {
				t.Errorf("%d expiry log entries, want %d:\n%s", got, pipeline.NoticeRetryCapacity, log)
			}
			if strings.Contains(log, "dropped") {
				t.Errorf("the fresh message was dropped:\n%s", log)
			}
			n.failWith(nil)
			clock.Add(pipeline.NoticeRetrySpacing)
			d.Tick(ctx)
			if got, want := texts(n.messages()), []string{"fresh escalation"}; !reflect.DeepEqual(got, want) {
				t.Errorf("delivered %q, want %q", got, want)
			}
		})
	}
}

// A fresh message arriving while a tick is sending the head of a full queue
// whose messages have all expired gives up the waiting ones, never the one
// being sent, and is delivered after it.
func TestNoticeExpiryKeepsMessageBeingSent(t *testing.T) {
	d, n, clock, out := retryEnv(t)
	ctx := context.Background()
	n.failWith(errOutage)
	for i := range pipeline.NoticeRetryCapacity {
		d.send(ctx, notify.Message{Text: fmt.Sprintf("held %d", i)})
	}
	entered, release := make(chan struct{}), make(chan struct{})
	n.mu.Lock()
	n.fail = func(m notify.Message) error {
		if m.Text == "held 0" {
			close(entered)
			<-release
		}
		return nil
	}
	n.mu.Unlock()

	clock.Add(pipeline.NoticeRetrySpacing)
	ticked := make(chan struct{})
	go func() { d.Tick(ctx); close(ticked) }()
	<-entered
	clock.Add(pipeline.NoticeRetryMaxAge)
	d.send(ctx, notify.Message{Text: "fresh escalation"})
	close(release)
	<-ticked

	if got, want := texts(n.messages()), []string{"held 0", "fresh escalation"}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
	log := out.String()
	if got := strings.Count(log, "notify: gave up after "); got != pipeline.NoticeRetryCapacity-1 {
		t.Errorf("%d expiry log entries, want %d:\n%s", got, pipeline.NoticeRetryCapacity-1, log)
	}
	if strings.Contains(log, ": held 0\n") || strings.Contains(log, "dropped") {
		t.Errorf("the message being sent or the fresh one was lost:\n%s", log)
	}
}

// hookedLog is a log that calls onWrite with each entry, outside any lock.
type hookedLog struct {
	lockedBuffer
	onWrite func(entry string)
}

func (l *hookedLog) Write(p []byte) (int, error) {
	n, err := l.lockedBuffer.Write(p)
	if l.onWrite != nil {
		l.onWrite(string(p))
	}
	return n, err
}

// A sender that gave up the last waiting message has its send reserved
// before it logs the expiry: a message arriving during that logging waits
// behind it instead of sending beside it, so the rate limit the first send
// then meets holds off both, in order.
func TestNoticeSendReservedWhileExpiryIsLogged(t *testing.T) {
	d, n, clock, _ := retryEnv(t)
	ctx := context.Background()
	out := &hookedLog{}
	d.Out = out
	n.failWith(errOutage)
	d.send(ctx, notify.Message{Text: "old news"})

	const asked = 5 * time.Minute
	var tried []string
	var failure error = &notify.RetryableError{Err: errors.New("too many requests"), After: asked}
	n.mu.Lock()
	n.fail = func(m notify.Message) error {
		tried = append(tried, m.Text)
		return failure
	}
	n.mu.Unlock()
	clock.Add(pipeline.NoticeRetryMaxAge)
	arrived := false
	out.onWrite = func(entry string) {
		if strings.Contains(entry, "gave up") && !arrived {
			arrived = true
			d.send(ctx, notify.Message{Text: "second"})
		}
	}
	d.send(ctx, notify.Message{Text: "first"})

	if !arrived {
		t.Fatalf("no message arrived during the expiry logging:\n%s", out.String())
	}
	n.mu.Lock()
	got := tried
	failure = nil
	n.mu.Unlock()
	if want := []string{"first"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tried %q, want %q: the second waits behind the reserved send", got, want)
	}

	clock.Add(asked - time.Second)
	d.Tick(ctx)
	if got := n.messages(); len(got) != 0 {
		t.Fatalf("delivered %q before the delay the channel asked for passed", texts(got))
	}
	clock.Add(time.Second)
	d.Tick(ctx)
	if got, want := texts(n.messages()), []string{"first", "second"}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
	if log := out.String(); !strings.Contains(log, "notify: gave up after 1h0m0s: old news") || strings.Contains(log, "dropped") {
		t.Errorf("log lacks the expiry or reports a drop:\n%s", log)
	}
}

// A message that arrives while another is being sent waits, and the sender
// asks for a tick when its send ends so the wait is short.
func TestNoticeHeldDuringSendWakesTick(t *testing.T) {
	d, n, _, _ := retryEnv(t)
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	n.mu.Lock()
	n.fail = func(m notify.Message) error {
		if m.Text == "first" {
			close(entered)
			<-release
		}
		return nil
	}
	n.mu.Unlock()
	sent := make(chan struct{})
	go func() { d.send(ctx, notify.Message{Text: "first"}); close(sent) }()
	<-entered
	d.send(ctx, notify.Message{Text: "second"})
	close(release)
	<-sent

	select {
	case <-d.tickNow:
	default:
		t.Fatal("no tick asked for with a message waiting")
	}
	d.Tick(ctx)
	if got, want := texts(n.messages()), []string{"first", "second"}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
}

// After the clock is set back, the expired messages sit behind a head that
// is not: they are given up all the same, by a fresh message's arrival at
// the full queue and by a tick, and the survivors keep their order.
func TestNoticeExpiryBehindUnexpiredHeadAfterClockCorrection(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fresh bool
		want  []string
	}{
		{"a fresh message arrives at the full queue", true, []string{"head", "fresh escalation"}},
		{"a tick drains", false, []string{"head"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, n, clock, out := retryEnv(t)
			ctx := context.Background()
			n.failWith(errOutage)
			const skew = 10 * time.Minute
			clock.Add(skew)
			d.send(ctx, notify.Message{Text: "head"})
			clock.Add(-skew)
			for i := range pipeline.NoticeRetryCapacity - 1 {
				d.send(ctx, notify.Message{Text: fmt.Sprintf("held %d", i)})
			}

			clock.Add(pipeline.NoticeRetryMaxAge)
			if tt.fresh {
				d.send(ctx, notify.Message{Text: "fresh escalation"})
				log := out.String()
				if got := strings.Count(log, "notify: gave up after 1h0m0s: held "); got != pipeline.NoticeRetryCapacity-1 {
					t.Errorf("%d expiry log entries on arrival, want %d:\n%s", got, pipeline.NoticeRetryCapacity-1, log)
				}
			}
			n.failWith(nil)
			d.Tick(ctx)

			if got := texts(n.messages()); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("delivered %q, want %q", got, tt.want)
			}
			log := out.String()
			if got := strings.Count(log, "notify: gave up after 1h0m0s: held "); got != pipeline.NoticeRetryCapacity-1 {
				t.Errorf("%d expiry log entries, want %d:\n%s", got, pipeline.NoticeRetryCapacity-1, log)
			}
			if strings.Contains(log, "dropped") || strings.Contains(log, ": head\n") {
				t.Errorf("a surviving message was lost:\n%s", log)
			}
		})
	}
}

func TestPendingNoticesRemove(t *testing.T) {
	tests := []struct {
		name          string
		indexes       []int
		removed, kept []string
	}{
		{"none", nil, nil, []string{"a", "b", "c", "d"}},
		{"ascending", []int{1, 3}, []string{"b", "d"}, []string{"a", "c"}},
		{"descending", []int{3, 0}, []string{"a", "d"}, []string{"b", "c"}},
		{"repeated", []int{2, 2}, []string{"c"}, []string{"a", "b", "d"}},
		{"outside the queue", []int{7, 1}, []string{"b"}, []string{"a", "c", "d"}},
		{"all", []int{0, 1, 2, 3}, []string{"a", "b", "c", "d"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &pendingNotices{}
			for _, text := range []string{"a", "b", "c", "d"} {
				p.queue = append(p.queue, pendingNotice{m: notify.Message{Text: text}})
			}
			var removed, kept []string
			for _, n := range p.remove(tt.indexes) {
				removed = append(removed, n.m.Text)
			}
			for _, n := range p.queue {
				kept = append(kept, n.m.Text)
			}
			if !reflect.DeepEqual(removed, tt.removed) || !reflect.DeepEqual(kept, tt.kept) {
				t.Errorf("remove(%v) = %q, leaving %q; want %q, leaving %q", tt.indexes, removed, kept, tt.removed, tt.kept)
			}
		})
	}
}

// A retry time set while the clock ran fast does not hold sending off once
// the clock is set back: the waiting message and a fresh one go out on the
// next tick, and so does a fresh one when nothing waits.
func TestNoticeSentAfterClockSetBack(t *testing.T) {
	const fast = 24 * time.Hour
	t.Run("a message waits", func(t *testing.T) {
		d, n, clock, out := retryEnv(t)
		ctx := context.Background()
		clock.Add(fast)
		n.failWith(errOutage)
		d.send(ctx, notify.Message{Text: "waiting"})
		clock.Add(-fast)
		n.failWith(nil)

		d.send(ctx, notify.Message{Text: "fresh"})
		d.Tick(ctx)
		if got, want := texts(n.messages()), []string{"waiting", "fresh"}; !reflect.DeepEqual(got, want) {
			t.Errorf("delivered %q, want %q", got, want)
		}
		// The old retry time stays forgotten when the clock comes back
		// within reach of it.
		clock.Add(fast - pipeline.NoticeRetryMaxAge/2)
		d.send(ctx, notify.Message{Text: "later"})
		if got, want := texts(n.messages()), []string{"waiting", "fresh", "later"}; !reflect.DeepEqual(got, want) {
			t.Errorf("delivered %q, want %q with the last sent at once", got, want)
		}
		if log := out.String(); strings.Contains(log, "gave up") || strings.Contains(log, "dropped") {
			t.Errorf("a message was lost:\n%s", log)
		}
	})
	t.Run("nothing waits", func(t *testing.T) {
		d, n, clock, _ := retryEnv(t)
		ctx := context.Background()
		clock.Add(fast)
		n.failWith(errOutage)
		d.send(ctx, notify.Message{Text: "old news"})
		// The waiting message expires, which leaves its retry time with
		// nothing waiting.
		clock.Add(pipeline.NoticeRetryMaxAge)
		d.Tick(ctx)
		clock.Add(-fast - pipeline.NoticeRetryMaxAge)
		n.failWith(nil)

		d.send(ctx, notify.Message{Text: "fresh"})
		clock.Add(fast - pipeline.NoticeRetryMaxAge/2)
		d.send(ctx, notify.Message{Text: "later"})
		if got, want := texts(n.messages()), []string{"fresh", "later"}; !reflect.DeepEqual(got, want) {
			t.Errorf("delivered %q, want %q, each at once", got, want)
		}
	})
}

// A background send that fails, asking for the longest delay, just as a tick
// starts to drain: the tick must not take the new retry time for one the
// clock was set back from and send at once. Whichever of the two gets to the
// queue first, nothing is sent again before the delay ends.
func TestNoticeRetryDelayHoldsAgainstConcurrentDrain(t *testing.T) {
	d, n, clock, out := retryEnv(t)
	ctx := context.Background()
	var tried []string
	var failure error = &notify.RetryableError{Err: errors.New("too many requests"), After: pipeline.NoticeRetryMaxAge}
	n.mu.Lock()
	n.fail = func(m notify.Message) error {
		tried = append(tried, m.Text)
		return failure
	}
	n.mu.Unlock()
	attempts := func() []string {
		n.mu.Lock()
		defer n.mu.Unlock()
		return slices.Clone(tried)
	}

	// The drain's first clock reading is taken, then the clock moves on and
	// the background send starts. The reading waits a moment for that send:
	// it ends only if the drain reads the clock outside the queue's lock.
	var armed atomic.Bool
	sent := make(chan struct{})
	d.SetNow(func() time.Time {
		now := clock.Now()
		if armed.CompareAndSwap(true, false) {
			clock.Add(time.Second)
			go func() {
				d.send(ctx, notify.Message{Text: "background"})
				close(sent)
			}()
			select {
			case <-sent:
			case <-time.After(200 * time.Millisecond):
			}
		}
		return now
	})
	armed.Store(true)
	d.retryNotices(ctx)
	<-sent
	d.Tick(ctx)
	if got, want := attempts(), []string{"background"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tried %q, want %q: the retry waits for the delay asked", got, want)
	}

	n.mu.Lock()
	failure = nil
	n.mu.Unlock()
	clock.Add(pipeline.NoticeRetryMaxAge - time.Second)
	d.Tick(ctx)
	if got := n.messages(); len(got) != 0 {
		t.Fatalf("delivered %q before the delay the channel asked for passed", texts(got))
	}
	// The delay asked is as long as a notice lives, so at its end the
	// background message is given up and a fresh one goes out.
	clock.Add(time.Second)
	d.Tick(ctx)
	d.send(ctx, notify.Message{Text: "fresh"})
	if got, want := texts(n.messages()), []string{"fresh"}; !reflect.DeepEqual(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
	if want := "notify: gave up after 1h0m0s: background"; !strings.Contains(out.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, out)
	}
}
