package contract

import (
	"strings"
	"testing"
	"time"
)

func TestBriefTimeLimit(t *testing.T) {
	briefs := map[string]func(time.Duration) string{
		"implement": func(d time.Duration) string { return ImplementInput{Mode: ModeNew, Limit: d}.Brief() },
		"review":    func(d time.Duration) string { return ReviewInput{Limit: d}.Brief() },
		"refine":    func(d time.Duration) string { return RefineInput{Limit: d}.Brief() },
		"replan":    func(d time.Duration) string { return ReplanInput{ID: "x-1", Limit: d}.Brief() },
	}
	for name, brief := range briefs {
		t.Run(name, func(t *testing.T) {
			if b := brief(45 * time.Minute); !strings.Contains(b, "Time limit: 45 minutes of run time.") {
				t.Errorf("a 45 minute limit is not in the brief:\n%s", b)
			}
			if b := brief(0); strings.Contains(b, "Time limit") {
				t.Errorf("no limit, but the brief names one:\n%s", b)
			}
		})
	}
}
