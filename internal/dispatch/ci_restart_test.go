package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/gitx"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// At stage ci and in the merge line, a stalled head whose base has nothing new
// is restarted with an empty commit, logging ci.restart and writing the
// restart record at the new head without bothering the lead.
func TestNoChecksEmptyCommitRestartsCI(t *testing.T) {
	for _, stage := range []string{beads.StageCI, beads.StageMerge} {
		t.Run(stage, func(t *testing.T) {
			id := "t-stalled"
			dir, remote, prHead, gh := repoUpToDateWithMain(t, id)
			gh.ci = func(string, int) string { return "none" }

			pr, err := gh.FindPR(context.Background(), "bead/"+id)
			if err != nil || pr == nil {
				t.Fatalf("FindPR: %v, %v", pr, err)
			}
			headAt, err := (&gitx.Repo{Dir: dir}).CommitTime(context.Background(), prHead)
			if err != nil {
				t.Fatal(err)
			}
			now := headAt.Add(pipeline.NoChecksAfter + time.Minute)
			state := pipeline.State{V: pipeline.StateVersion, PR: pr.URL, Updated: headAt}
			if stage == beads.StageMerge {
				state.Review = pipeline.Review{PR: pr.URL, Verdict: "merge", Head: prHead, Since: headAt}
			}
			rawState, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			b := beads.Bead{
				ID:       id,
				Title:    "Stalled PR",
				Status:   "open",
				Labels:   []string{stage},
				Metadata: map[string]json.RawMessage{beads.MetaKey: rawState},
			}
			listData, err := json.Marshal([]beads.Bead{b})
			if err != nil {
				t.Fatal(err)
			}
			listPath := filepath.Join(dir, "beads.json")
			if err := os.WriteFile(listPath, listData, 0o644); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "bd")
			script := `#!/bin/sh
if [ "$1" = "list" ]; then
	for a; do
		if [ "$a" = "--label" ]; then
			echo '[]'
			exit 0
		fi
	done
	cat "` + listPath + `"
	exit 0
fi
for a; do
	case "$a" in
	update|comment|comments)
		exit 0
		;;
	esac
done
exit 1
`
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			var recs []runrec.Doc
			n := &fakeNotifier{}
			r := testRepo(&Repo{
				Name: "demo", Path: dir,
				BD: &beads.Client{Dir: dir, Bin: bin}, GH: gh, Git: &gitx.Repo{Dir: dir},
				Log:      events.Open(dir, "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) },
			}, defaultRepo())
			d := New(&config.Global{Cap: 1, RepoCap: 1, AutoMerge: true}, []*Repo{r}, nil, n, &bytes.Buffer{})
			d.Workspace = newFakeWorkspace(t.TempDir())
			d.SetNow(func() time.Time { return now })

			d.tickRepo(context.Background(), r, &config.Control{})

			gh.mu.Lock()
			empties, updates := gh.emptyCommits, gh.updates
			gh.mu.Unlock()
			if empties != 1 || updates != 0 {
				t.Fatalf("emptyCommits=%d updates=%d, want 1 and 0", empties, updates)
			}

			newHead := run(t, remote, "git", "rev-parse", "refs/heads/bead/"+id)
			if newHead == prHead {
				t.Fatalf("branch head did not advance past %s", prHead)
			}
			if gotTree, wantTree := run(t, remote, "git", "rev-parse", newHead+"^{tree}"), run(t, remote, "git", "rev-parse", prHead+"^{tree}"); gotTree != wantTree {
				t.Errorf("tree = %s, want %s", gotTree, wantTree)
			}
			if parents := run(t, remote, "git", "rev-list", "--parents", "-n", "1", newHead); parents != newHead+" "+prHead {
				t.Errorf("parents = %q, want %q", parents, newHead+" "+prHead)
			}
			if msg := run(t, remote, "git", "log", "-1", "--format=%s", newHead); msg != "Start CI again" {
				t.Errorf("commit message = %q, want %q", msg, "Start CI again")
			}

			if stage == beads.StageMerge {
				run(t, dir, "git", "fetch", "-q", "origin")
				ok, err := r.Git.CleanUpdate(context.Background(), prHead, newHead, "origin/main")
				if err != nil || !ok {
					t.Errorf("CleanUpdate after empty commit = %v, %v; want true", ok, err)
				}
			}

			if len(n.messages()) != 0 {
				t.Errorf("unexpected notices to lead: %s", n.texts())
			}
			evs, err := events.Read(events.Path(dir))
			if err != nil {
				t.Fatal(err)
			}
			var restarted bool
			for _, e := range evs {
				if e.Event == events.CINone || e.Event == events.Escalated {
					t.Errorf("unexpected event %s: %+v", e.Event, e)
				}
				if e.Bead == id && e.Event == events.CIRestart {
					restarted = true
					if e.Detail != "empty commit at "+prHead {
						t.Errorf("ci.restart detail = %q, want %q", e.Detail, "empty commit at "+prHead)
					}
				}
			}
			if !restarted {
				t.Errorf("no %s event logged; events = %+v", events.CIRestart, evs)
			}
			if len(recs) != 1 || recs[0].Mode != runrec.ModeStalled || recs[0].Head != newHead || recs[0].Outcome != stage {
				t.Errorf("records = %+v, want one stalled record at %s with outcome %s", recs, newHead, stage)
			}
		})
	}
}

// In the merge line, a transient error from EmptyCommit records nothing so the
// next tick retries, while a non-transient refusal records the restart at the
// old head so the next deadline asks the lead.
func TestRestartChecksEmptyCommitErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		errText  string
		wantRecs int
	}{
		{"transient records nothing", "HTTP 502: Bad Gateway", 0},
		{"refusal records at old head", "gh: Update is not a fast forward (HTTP 422)", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "t-err"
			dir, _, prHead, gh := repoUpToDateWithMain(t, id)
			gh.emptyErr = tc.errText
			pr, err := gh.FindPR(context.Background(), "bead/"+id)
			if err != nil || pr == nil {
				t.Fatalf("FindPR: %v, %v", pr, err)
			}
			bin := filepath.Join(dir, "bd")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			var recs []runrec.Doc
			r := testRepo(&Repo{
				Name: "demo", Path: dir,
				BD: &beads.Client{Dir: dir, Bin: bin}, GH: gh, Git: &gitx.Repo{Dir: dir},
				Log:      events.Open(dir, "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) },
			}, defaultRepo())
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &bytes.Buffer{})
			d.SetNow(func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) })
			v := pipeline.View{
				Bead: &beads.Bead{ID: id, Title: "Err", Status: "open", Labels: []string{beads.StageMerge}},
				PR:   pr,
			}
			d.restartChecks(context.Background(), r, v, pipeline.RestartChecks{Head: prHead, Method: pipeline.RestartEmptyCommit})
			if len(recs) != tc.wantRecs {
				t.Fatalf("records = %+v, want %d", recs, tc.wantRecs)
			}
			if tc.wantRecs == 1 && (recs[0].Mode != runrec.ModeStalled || recs[0].Head != prHead) {
				t.Errorf("record = %+v, want ModeStalled at %s", recs[0], prHead)
			}
		})
	}
}

// After a branch update to restart CI succeeds, reading the PR gives the new
// head to record; if that read fails, the error is logged with the fallback
// head and the restart event and record still land at the old head.
func TestRestartChecksUpdateFollowUpPRRead(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prErrText string
	}{
		{"PR read fails uses old head and logs error", "HTTP 502: bad gateway"},
		{"PR read succeeds records new head", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "t-upd"
			dir, remote, prHead, gh := repoUpToDateWithMain(t, id)
			run(t, dir, "git", "checkout", "-q", "main")
			writeFile(t, filepath.Join(dir, "main.txt"), "ahead\n")
			run(t, dir, "git", "add", "main.txt")
			run(t, dir, "git", "commit", "-qm", "main moves")
			run(t, dir, "git", "push", "-q", "origin", "main")

			pr, err := gh.FindPR(context.Background(), "bead/"+id)
			if err != nil || pr == nil {
				t.Fatalf("FindPR: %v, %v", pr, err)
			}
			if tc.prErrText != "" {
				gh.prErr, gh.prErrText = pr.URL, tc.prErrText
			}

			bin := filepath.Join(dir, "bd")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			var recs []runrec.Doc
			var out bytes.Buffer
			r := testRepo(&Repo{
				Name: "demo", Path: dir,
				BD: &beads.Client{Dir: dir, Bin: bin}, GH: gh, Git: &gitx.Repo{Dir: dir},
				Log:      events.Open(dir, "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) },
			}, defaultRepo())
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &out)
			d.SetNow(func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) })
			v := pipeline.View{
				Bead: &beads.Bead{ID: id, Title: "Update", Status: beads.StatusOpen, Labels: []string{beads.StageMerge}},
				PR:   pr,
			}

			d.restartChecks(context.Background(), r, v, pipeline.RestartChecks{Head: prHead, Method: pipeline.RestartUpdate})

			gh.mu.Lock()
			updates := gh.updates
			gh.mu.Unlock()
			if updates != 1 {
				t.Fatalf("updates = %d, want 1", updates)
			}
			newHead := run(t, remote, "git", "rev-parse", "refs/heads/bead/"+id)
			if newHead == prHead {
				t.Fatalf("branch head did not advance past %s", prHead)
			}

			wantHead := newHead
			if tc.prErrText != "" {
				wantHead = prHead
				log := out.String()
				if !strings.Contains(log, tc.prErrText) {
					t.Errorf("log lacks read error %q:\n%s", tc.prErrText, log)
				}
				if !strings.Contains(log, "old head "+prHead) {
					t.Errorf("log does not say old head %s is used:\n%s", prHead, log)
				}
			} else if out.Len() != 0 {
				t.Errorf("unexpected log output on successful PR read:\n%s", out.String())
			}

			evs, err := events.Read(events.Path(dir))
			if err != nil {
				t.Fatal(err)
			}
			var restarted bool
			for _, e := range evs {
				if e.Bead == id && e.Event == events.CIRestart {
					restarted = true
					if e.Detail != "update at "+prHead || e.Link != pr.URL {
						t.Errorf("ci.restart = %+v, want detail %q and link %q", e, "update at "+prHead, pr.URL)
					}
				}
			}
			if !restarted {
				t.Errorf("no %s event logged; events = %+v", events.CIRestart, evs)
			}
			if len(recs) != 1 || recs[0].Mode != runrec.ModeStalled || recs[0].Head != wantHead {
				t.Errorf("records = %+v, want one ModeStalled record at %s", recs, wantHead)
			}
		})
	}
}

func TestRestartUpdateFailures(t *testing.T) {
	for _, tc := range []struct {
		name, stage, failure string
		wantStage            string
		wantNotices          int
	}{
		{"CI refusal", beads.StageCI, "HTTP 422: refused", beads.StageCI, 2},
		{"CI conflict", beads.StageCI, "merge conflict", beads.StageChanges, 0},
		{"merge conflict", beads.StageMerge, "merge conflict", beads.StageChanges, 0},
		{"CI conflict and no answer", beads.StageCI, "HTTP 502: conflict", beads.StageChanges, 0},
		{"merge conflict and no answer", beads.StageMerge, "HTTP 502: conflict", beads.StageMerge, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := beads.Bead{ID: "t-restart", Status: beads.StatusOpen, Labels: []string{tc.stage}}
			store := newMemBeadStore(b)
			gh := &fakeGitHub{updateErr: tc.failure}
			n := &fakeNotifier{}
			var recs []runrec.Doc
			r := testRepo(&Repo{
				Name: "demo", BD: store, GH: gh, Log: events.Open(t.TempDir(), "demo"),
				onRecord: func(_ string, d runrec.Doc) { recs = append(recs, d) },
			}, defaultRepo())
			d := New(&config.Global{}, []*Repo{r}, nil, n, &bytes.Buffer{})
			v := pipeline.View{Bead: &b, PR: &ghtype.PR{Number: 1, HeadRefOid: "h1"}, BaseAhead: true}
			ctx := t.Context()
			if tc.stage == beads.StageMerge {
				d.restartChecks(ctx, r, v, pipeline.RestartFor(v))
			} else {
				d.noChecks(ctx, r, v)
				if tc.wantNotices > 0 {
					d.noChecks(ctx, r, v)
					if len(n.messages()) != 1 {
						t.Fatalf("same head notices = %s, want one", n.texts())
					}
					v.PR.HeadRefOid = "h2"
					d.noChecks(ctx, r, v)
					if gh.updates != 3 {
						t.Errorf("updates = %d, want 3", gh.updates)
					}
				}
			}
			if len(n.messages()) != tc.wantNotices {
				t.Errorf("notices = %s, want %d", n.texts(), tc.wantNotices)
			}
			got, err := store.Show(ctx, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Stage() != tc.wantStage {
				t.Errorf("stage = %s, want %s", got.Stage(), tc.wantStage)
			}
			if tc.wantStage == beads.StageChanges {
				if len(recs) != 1 || recs[0].Mode != runrec.ModeUpdate {
					t.Errorf("records = %+v, want one update", recs)
				}
			} else if len(recs) != 0 {
				t.Errorf("unexpected records: %+v", recs)
			}
		})
	}
}

// rerunGitHub hears each workflow run rerun.
type rerunGitHub struct {
	GitHub
	onRerun func(runID int64)
}

func (g rerunGitHub) RerunFailed(_ context.Context, runID int64) error {
	g.onRerun(runID)
	return nil
}

// The record counts the rerun, so it is written before GitHub is asked, and
// nothing is rerun or logged as rerun without it.
func TestRerunRecordsFirst(t *testing.T) {
	for _, tc := range []struct {
		name     string
		assignee string // someone else took the bead: the record's write is refused
		want     []string
	}{
		{"recorded", "", []string{"record", "rerun 7", "rerun 8"}},
		{"record refused", "someone", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := beads.Bead{ID: "t-rerun", Status: beads.StatusOpen, Assignee: tc.assignee, Labels: []string{beads.StageCI}}
			var steps []string
			dir := t.TempDir()
			r := testRepo(&Repo{
				Name: "demo", BD: newMemBeadStore(b), Log: events.Open(dir, "demo"),
				GH:       rerunGitHub{onRerun: func(id int64) { steps = append(steps, fmt.Sprintf("rerun %d", id)) }},
				onRecord: func(string, runrec.Doc) { steps = append(steps, "record") },
			}, defaultRepo())
			var out bytes.Buffer
			d := New(&config.Global{}, []*Repo{r}, nil, &fakeNotifier{}, &out)
			job := func(name, run string) ghtype.Check {
				return ghtype.Check{Name: name, DetailsURL: "https://github.com/o/r/actions/runs/" + run + "/job/1"}
			}
			d.rerun(t.Context(), r, pipeline.View{Bead: &b, PR: &ghtype.PR{Number: 1, HeadRefOid: "h1"}},
				pipeline.Rerun{Head: "h1", Kind: pipeline.RerunInfra, Checks: []ghtype.Check{job("test", "7"), job("lint", "8"), job("vet", "7")}})

			if !slices.Equal(steps, tc.want) {
				t.Errorf("steps = %q, want %q", steps, tc.want)
			}
			evs, err := events.Read(events.Path(dir))
			if err != nil {
				t.Fatal(err)
			}
			reran := slices.ContainsFunc(evs, func(e events.Event) bool { return e.Event == events.CIRerun })
			if recorded := tc.want != nil; reran != recorded {
				t.Errorf("%s event logged = %v, want %v", events.CIRerun, reran, recorded)
			}
			if refused := strings.Contains(out.String(), "nothing rerun"); refused != (tc.want == nil) {
				t.Errorf("log says nothing was rerun = %v:\n%s", refused, out.String())
			}
		})
	}
}
