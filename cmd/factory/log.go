package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
)

type logCmd struct {
	Follow bool   `short:"f" help:"Follow new events."`
	Bead   string `help:"Only this bead." placeholder:"ID"`
	Event  string `help:"Only events starting with this name." placeholder:"NAME"`
	N      int    `short:"n" default:"50" help:"Lines of history."`
}

func (c logCmd) Run(ctx context.Context) error {
	if c.N < 0 {
		return fmt.Errorf("-n must be 0 or more")
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return err
	}
	filter := events.Filter{Bead: c.Bead, Event: c.Event}
	paths := make([]string, len(g.Repos))
	offs := make([]int64, len(g.Repos))
	var all []events.Event
	for i, r := range g.Repos {
		paths[i] = events.Path(r.Path)
		var evs []events.Event
		evs, offs[i], _ = events.ReadFrom(paths[i], 0)
		all = append(all, evs...)
	}
	sortEvents(all)
	var shown []events.Event
	for _, e := range all {
		if filter.Match(e) {
			shown = append(shown, e)
		}
	}
	if len(shown) > c.N {
		shown = shown[len(shown)-c.N:]
	}
	for _, e := range shown {
		fmt.Println(events.Format(e))
	}
	if !c.Follow {
		return nil
	}
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		for i, p := range paths {
			var evs []events.Event
			evs, offs[i], _ = events.ReadFrom(p, offs[i])
			for _, e := range evs {
				if filter.Match(e) {
					fmt.Println(events.Format(e))
				}
			}
		}
	}
}

func sortEvents(evs []events.Event) {
	slices.SortStableFunc(evs, func(a, b events.Event) int { return a.Time.Compare(b.Time) })
}
