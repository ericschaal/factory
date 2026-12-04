package dispatch

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestPrepareImplementStoppedModel(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	h := newHarness(t, 1, false)
	cases := []struct {
		name        string
		fresh       bool
		session     string
		stopped     *pipeline.Stopped
		wantModel   string
		wantSession string
	}{
		{
			name:      "another model takes over in existing worktree",
			fresh:     false,
			session:   "",
			stopped:   &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"},
			wantModel: "claude:claude-sonnet-5-5",
		},
		{
			name:        "resumes author session instead of stopped session",
			fresh:       false,
			session:     "s-author",
			stopped:     &pipeline.Stopped{Model: "agy:gemini-4", Session: "s-stopped"},
			wantModel:   "agy:gemini-4",
			wantSession: "s-author",
		},
		{
			name:        "resumes stopped session",
			fresh:       false,
			session:     "s-1",
			stopped:     &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"},
			wantModel:   "",
			wantSession: "s-1",
		},
		{
			name:      "fresh worktree with fresh session",
			fresh:     true,
			session:   "",
			stopped:   &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"},
			wantModel: "",
		},
		{
			name:        "fresh worktree drops stopped session",
			fresh:       true,
			session:     "s-1",
			stopped:     &pipeline.Stopped{Model: "claude:claude-sonnet-5-5", Session: "s-1"},
			wantModel:   "",
			wantSession: "",
		},
		{
			name:      "no stopped run",
			fresh:     false,
			session:   "",
			stopped:   nil,
			wantModel: "",
		},
		{
			name:      "stopped run without model",
			fresh:     false,
			session:   "",
			stopped:   &pipeline.Stopped{Session: "s-1"},
			wantModel: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := h.bead(c.name, "f.txt", "x\n")
			b := h.show(id)
			if !c.fresh {
				h.workspace(id)
			}
			lr := &liveRun{
				id:   "run-" + id,
				repo: h.r,
				bead: b,
				start: pipeline.Start{
					Skill:   runrec.SkillImplement,
					Mode:    "new",
					Model:   "agy:gemini-4",
					Session: c.session,
				},
			}
			j, files, err := h.d.prepareImplement(h.ctx, lr, pipeline.State{Stopped: c.stopped})
			if err != nil {
				t.Fatal(err)
			}
			if j.In.StoppedModel != c.wantModel {
				t.Errorf("StoppedModel = %q, want %q", j.In.StoppedModel, c.wantModel)
			}
			if lr.start.Session != c.wantSession {
				t.Errorf("start.Session = %q, want %q", lr.start.Session, c.wantSession)
			}
			brief := files["brief.md"]
			hasLine := strings.Contains(brief, "was stopped before it finished")
			if hasLine != (c.wantModel != "") {
				t.Errorf("brief has stopped-run line = %v, want %v:\n%s", hasLine, c.wantModel != "", brief)
			}
			if c.wantModel != "" && !strings.Contains(brief, c.wantModel) {
				t.Errorf("brief lacks stopped model %q:\n%s", c.wantModel, brief)
			}
		})
	}
}

// A workspace whose clone step failed after its volume was made has neither
// work nor session: the next run's is new, and starts a fresh session.
func TestPrepareImplementHalfMadeWorkspaceIsNew(t *testing.T) {
	h := newHarness(t, 1, false)
	id := h.bead("Half made", "f.txt", "x\n")
	b := h.show(id)
	h.ws.failClone = func(string) error { return errors.New("clone step: killed") }
	start := func() (*liveRun, *implementJob, error) {
		lr := &liveRun{id: "run-" + id, repo: h.r, bead: b,
			start: pipeline.Start{Skill: runrec.SkillImplement, Mode: "new", Model: "claude:claude-sonnet-5-5", Session: "s-1"}}
		j, _, err := h.d.prepareImplement(h.ctx, lr, pipeline.State{})
		return lr, j, err
	}
	if _, _, err := start(); err == nil {
		t.Fatal("the failed clone step went unnoticed")
	}
	if !h.ws.exists(beadWS(h.r, id)) {
		t.Fatal("the failed clone left no volume: the case is not set up")
	}
	h.ws.failClone = nil
	lr, j, err := start()
	if err != nil {
		t.Fatal(err)
	}
	if !j.In.NewClone || lr.start.Session != "" {
		t.Errorf("NewClone %v, session %q; want a new clone in a fresh session", j.In.NewClone, lr.start.Session)
	}
}
