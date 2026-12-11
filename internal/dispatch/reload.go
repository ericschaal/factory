package dispatch

import (
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/config"
)

// SetConfigFile enables reloads from path using the modification time observed
// before the startup read. Call it before Run. A zero stamp requests a read on
// the first tick.
func (d *Dispatcher) SetConfigFile(path string, stamp time.Time) {
	d.configFile = path
	d.configStamp = stamp
}

// reload reads the config file again when it changed since the last read, so an
// edit applies without a restart: caps, auto-merge, models and each repo's
// test command at once. A repo added or removed applies at the next start;
// it is named in the log. A config that does not load or check leaves the
// one in force, and its error is logged once.
func (d *Dispatcher) reload() {
	if d.configFile == "" {
		return
	}
	st, err := os.Stat(d.configFile)
	if err != nil {
		d.reloadFailed(err.Error())
		return
	}
	if st.ModTime().Equal(d.configStamp) {
		return
	}
	d.configStamp = st.ModTime()
	g, err := config.ReadGlobal(d.configFile)
	if err == nil {
		err = d.checkModels(g.Models)
	}
	cfgs := make([]*config.Repo, len(d.Repos))
	for i, r := range d.Repos {
		if err != nil {
			break
		}
		if !registered(g, r.Path) {
			continue // removed: it keeps its config until the restart
		}
		cfgs[i], err = g.Repo(r.Path)
	}
	if err != nil {
		d.reloadFailed(err.Error() + "; the config read before stays in force")
		return
	}
	d.configFailed = ""
	d.SetGlobal(g)
	for i, r := range d.Repos {
		if cfgs[i] == nil {
			d.logf("config: %s is no longer registered; the factory works on it until its next start", r.Path)
			continue
		}
		r.SetConfig(cfgs[i])
	}
	d.logf("config: read %s again", d.configFile)
	for _, e := range g.Repos {
		if !slices.ContainsFunc(d.Repos, func(r *Repo) bool { return filepath.Clean(r.Path) == filepath.Clean(e.Path) }) {
			d.logf("config: %s is new; restart the factory to work on it", e.Path)
		}
	}
}

// registered reports whether g registers the repo at path.
func registered(g *config.Global, path string) bool {
	return slices.ContainsFunc(g.Repos, func(e config.RepoEntry) bool { return filepath.Clean(e.Path) == filepath.Clean(path) })
}

func (d *Dispatcher) reloadFailed(msg string) {
	if msg != d.configFailed {
		d.logf("config: %s", msg)
		d.configFailed = msg
	}
}
