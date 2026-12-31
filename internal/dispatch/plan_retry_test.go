package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

var errPlanResponseLost = errors.New("temporary database failure")

type planRetryStore struct {
	beadStore
	beads          []beads.Bead
	specs          []beads.Spec
	calls          int
	commitsOnError bool
	commentErr     error
}

func (s *planRetryStore) File(_ context.Context, _ string, spec beads.Spec) (string, error) {
	s.calls++
	if s.calls == 2 && !s.commitsOnError {
		return "", errPlanResponseLost
	}
	id := fmt.Sprintf("sample-%d", len(s.beads)+1)
	s.beads = append(s.beads, beads.Bead{ID: id, Title: spec.Title, Status: spec.Status, Type: spec.Type, Metadata: spec.Metadata})
	s.specs = append(s.specs, spec)
	if s.calls == 2 {
		return "", errPlanResponseLost
	}
	return id, nil
}

func (s *planRetryStore) List(context.Context, string, string) ([]beads.Bead, error) {
	return s.beads, nil
}
func (s *planRetryStore) Comment(context.Context, string, string, string) error { return s.commentErr }
func (*planRetryStore) Lint(context.Context, string) string                     { return "" }
func (*planRetryStore) KVGet(context.Context, string) (string, bool, error)     { return "", false, nil }

func TestApplyPlanRecoversPartiallyFiledItems(t *testing.T) {
	for _, test := range []struct {
		name      string
		committed bool
	}{
		{"failed before create", false},
		{"response lost after create", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &planRetryStore{commitsOnError: test.committed}
			path := t.TempDir()
			r := &Repo{Name: "sample", Path: path, BD: store, Log: events.Open(path, "sample")}
			door := doorBacklog{Repo: r}
			p := contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "First task"), readyBead("b", "Second task")}}
			p.Beads[1].Deps = []string{"a"}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			report, err := door.File(t.Context(), raw)
			if !errors.Is(err, errPlanResponseLost) || !strings.Contains(report, "sample-1") {
				t.Fatalf("first apply receipt = %q, err = %v, want the first bead ID and the temporary error", report, err)
			}
			report, err = door.File(t.Context(), raw)
			if err != nil || len(store.beads) != 2 || !strings.Contains(report, "sample-1 was filed on an earlier attempt") {
				t.Fatalf("retry receipt = %q, err = %v, beads = %v", report, err, store.beads)
			}
			if !slices.Equal(store.specs[1].Deps, []string{"sample-1"}) {
				t.Errorf("second bead dependencies = %v, want the recovered first bead ID", store.specs[1].Deps)
			}
		})
	}
}

func TestPlanRecoveryRequiresMatchingPlanIdentity(t *testing.T) {
	store := &planRetryStore{}
	path := t.TempDir()
	r := &Repo{Name: "sample", Path: path, BD: store, Log: events.Open(path, "sample")}
	door := doorBacklog{Repo: r}
	p := contract.Plan{Beads: []contract.PlannedBead{readyBead("a", "Same title")}}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := door.File(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	p.Beads[0].Description = "Different work with the same title"
	unrelated, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := door.File(t.Context(), unrelated); err == nil || !strings.Contains(err.Error(), "already filed as sample-1") {
		t.Errorf("unrelated plan with same title: %v, want duplicate title rejection", err)
	}
}

func TestApplyPlanWarnsOfUnrecordedFiling(t *testing.T) {
	for _, test := range []struct {
		name       string
		unwritable bool
		commentErr error
	}{
		{"writable log", false, nil},
		{"unwritable log", true, nil},
		{"unwritable log and failed comment", true, errors.New("comment refused")},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := t.TempDir()
			journal := events.Path(path)
			var want string
			if test.commentErr != nil {
				want += fmt.Sprintf("sample-1: record comment: %v\n", test.commentErr)
			}
			if test.unwritable {
				if err := os.MkdirAll(journal, 0o755); err != nil {
					t.Fatal(err)
				}
				want += fmt.Sprintf("sample-1: record bead.filed: open %s: %v\n", journal, syscall.EISDIR)
			}
			store := &planRetryStore{commentErr: test.commentErr}
			r := &Repo{Name: "sample", Path: path, BD: store, Log: events.Open(path, "sample")}
			bead := readyBead("a", "First task")
			bead.Description = "You get: the first task."

			report, err := ApplyPlan(t.Context(), r, contract.Plan{Beads: []contract.PlannedBead{bead}}, "opus", "interactive")
			if err != nil {
				t.Fatalf("ApplyPlan: %v", err)
			}
			if store.calls != 1 {
				t.Errorf("filed %d times, want once", store.calls)
			}
			table, warnings, _ := strings.Cut(report, "\nlint:\n")
			if !strings.Contains(table, "\nsample-1  First task") {
				t.Errorf("table = %q, want a row for sample-1", table)
			}
			if warnings != want {
				t.Errorf("warnings = %q, want %q", warnings, want)
			}
			if test.unwritable {
				return
			}
			evs, err := events.Read(journal)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != 1 || evs[0].Event != events.BeadFiled || evs[0].Bead != "sample-1" || evs[0].Title != "First task" ||
				evs[0].Detail != strings.Join(store.specs[0].Labels, " ") {
				t.Errorf("events = %+v, want one %s for sample-1", evs, events.BeadFiled)
			}
		})
	}
}
