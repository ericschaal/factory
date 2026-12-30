package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

type usageCmd struct {
	Since string `help:"Local date (YYYY-MM-DD), days including today (7d), or all. Default 7d, all for a bead."`
	Repo  string `help:"Only this repository."`
	Bead  string `help:"Only this bead, including each run." placeholder:"ID"`
	By    string `enum:"repo,stage,model,bead,day" default:"stage" help:"Group by repo, stage, model, bead or day."`
}

func (c usageCmd) since(now time.Time) (time.Time, error) {
	switch {
	case c.Since == "all" || c.Since == "" && c.Bead != "":
		return time.Time{}, nil
	case c.Since == "":
		return pipeline.DayStart(now).AddDate(0, 0, -6), nil
	case strings.HasSuffix(c.Since, "d"):
		n, err := strconv.ParseUint(strings.TrimSuffix(c.Since, "d"), 10, 16)
		if err == nil && n > 0 {
			return pipeline.DayStart(now).AddDate(0, 0, 1-int(n)), nil
		}
	default:
		if day, err := time.ParseInLocation(time.DateOnly, c.Since, now.Location()); err == nil {
			return day, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid --since %q, use a date, 7d or all", c.Since)
}

func (c usageCmd) Run() error {
	now := time.Now()
	since, err := c.since(now)
	if err != nil {
		return err
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return err
	}
	found := false
	var all []events.Event
	for _, r := range g.Repos {
		if c.Repo != "" && c.Repo != filepath.Base(r.Path) {
			continue
		}
		found = true
		var evs []events.Event
		if c.Bead != "" {
			evs, err = events.ReadBead(events.Path(r.Path), c.Bead)
		} else {
			evs, err = events.Read(events.Path(r.Path))
		}
		if err != nil {
			return err
		}
		all = append(all, evs...)
	}
	if !found && c.Repo != "" {
		return fmt.Errorf("unknown repository %q", c.Repo)
	}
	sortEvents(all)
	return c.write(os.Stdout, all, since, now)
}

func money(usd float64) string {
	if usd > 0 && usd < .01 {
		return "<$0.01"
	}
	return fmt.Sprintf("$%.2f", usd)
}

func apiCost(t pipeline.UsageTotals) string {
	if t.Unknown > 0 {
		if t.USD == 0 {
			return "unknown"
		}
		return money(t.USD) + "+"
	}
	return money(t.USD)
}

func quantity(n int64, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

func (c usageCmd) write(out io.Writer, evs []events.Event, since, until time.Time) error {
	runs := pipeline.UsageWindow(pipeline.UsageRuns(evs), since, until)
	t := pipeline.TotalUsage(runs)
	o := pipeline.DeliveryOutcomes(evs, since, until)
	window := "All history"
	if !since.IsZero() {
		window = "Since " + since.Format(time.DateOnly)
	}
	if c.Bead != "" {
		window += " · " + c.Bead
	}
	if c.Repo != "" {
		window += " · " + c.Repo
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "%s  ·  %d merged  ·  %s  ·  %s\n", window, o.Merged, quantity(int64(o.Escalated), "escalation"), quantity(int64(o.Escapes), "escape"))
	if o.Reviewed > 0 {
		fmt.Fprintf(w, "%d/%d accepted on first review\n", o.Accepted, o.Reviewed)
	}
	for _, check := range pipeline.ImprovementChecks(evs, since, until) {
		fmt.Fprintln(w, "Improvement · "+check)
	}
	if len(runs) == 0 {
		fmt.Fprintln(w, "No completed runs.")
		return w.Flush()
	}
	fmt.Fprintf(w, "%s  ·  %s  ·  %s API equivalent (%s estimated)\n", quantity(int64(t.Runs), "run"), quantity(t.Tokens(), "token"), apiCost(t), money(t.Estimated))
	if t.USD > 0 {
		fmt.Fprintf(w, "%s reported by CLIs  ·  %.1f%% of known cost on changes", money(t.CostUSD), 100*t.ReworkUSD/t.USD)
		if o.Merged > 0 {
			fmt.Fprintf(w, "  ·  %s known cost per merge in window", money(t.USD/float64(o.Merged)))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "%d unpriced or partial (%d missing usage)  ·  %d with inferred models\n", t.Unknown, t.Missing, t.Inferred)
	fmt.Fprintln(w, "Estimates use standard API rates. Subscription bills may differ. + means incomplete.")
	fmt.Fprintf(w, "\n%s\tRUNS\tINPUT\tOUTPUT\tREAD\tWRITE\tAPI USD\tEST. PART\tUNPRICED\n", strings.ToUpper(c.By))
	for _, g := range pipeline.GroupUsage(runs, c.By) {
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%d\n", g.Label, g.Runs, g.Input, g.Output, g.CacheRead, g.CacheWrite,
			apiCost(g.UsageTotals), money(g.Estimated), g.Unknown)
	}
	if c.Bead != "" {
		fmt.Fprintln(w, "\nENDED\tSTAGE\tMODEL (* inferred)\tTIME\tTOKENS\tAPI USD\tOUTCOME")
		for _, r := range runs {
			var models []string
			for _, m := range r.Models {
				label := m.Model
				if m.Inferred {
					label += "*"
				}
				models = append(models, label)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", r.Time.Local().Format(time.DateTime), r.Stage, strings.Join(models, ", "),
				time.Duration(r.Total.Seconds)*time.Second, r.Total.Tokens(), apiCost(r.Total), r.Outcome)
		}
	}
	return w.Flush()
}
