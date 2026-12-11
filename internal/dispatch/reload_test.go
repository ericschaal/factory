package dispatch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/config"
)

// An edit to the config applies on the next tick without a restart; one that
// does not load or check leaves the config in force and is logged once; a
// repo added or removed waits for the restart.
func TestReload(t *testing.T) {
	const start = "cap = 2\nrepo_cap = 1\n[models]\nplan = \"claude:a\"\n\n[[repo]]\npath = \"/src/app\"\ntest = \"make check\"\n"
	cases := []struct {
		name     string
		body     string
		wantCap  int
		wantTest string
		wantPlan string
		wantLog  string
	}{
		{"caps, models and test apply",
			"cap = 7\nrepo_cap = 1\n[models]\nplan = \"claude:b\"\n\n[[repo]]\npath = \"/src/app\"\ntest = \"make all\"\n",
			7, "make all", "claude:b", "again"},
		{"a broken file keeps the config",
			"cap = \n", 2, "make check", "claude:a", "the config read before stays in force"},
		{"a model with no backend keeps the config",
			"cap = 7\n[models]\nplan = \"nope:x\"\n\n[[repo]]\npath = \"/src/app\"\ntest = \"make all\"\n",
			2, "make check", "claude:a", "models.plan"},
		{"a repo with no test keeps the config",
			"cap = 7\n\n[[repo]]\npath = \"/src/app\"\n",
			2, "make check", "claude:a", "no test command"},
		{"a removed repo keeps its config until the restart",
			"cap = 7\n[models]\nplan = \"claude:b\"\n",
			7, "make check", "claude:a", "no longer registered"},
		{"a new repo waits for the restart",
			start + "\n[[repo]]\npath = \"/src/new\"\ntest = \"make\"\n",
			2, "make check", "claude:a", "/src/new is new"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "config.toml")
			write := func(body string, at time.Time) {
				t.Helper()
				if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(p, at, at); err != nil {
					t.Fatal(err)
				}
			}
			write(start, time.Unix(1000, 0))
			st, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			g, err := config.ReadGlobal(p)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := g.Repo("/src/app")
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			r := testRepo(&Repo{Name: "app", Path: "/src/app"}, cfg)
			d := New(g, []*Repo{r}, map[string]agent.Backend{"claude": &fakeBackend{}}, nil, &out)
			d.SetConfigFile(p, st.ModTime())
			editedAt := time.Unix(2000, 0)
			write(c.body, editedAt)
			d.reload()
			log := out.String()
			current := d.Global()
			write("cap = 99\n", editedAt)
			d.reload()
			if d.Global() != current || out.String() != log {
				t.Fatal("reload with the same mtime changed the config or wrote a log")
			}
			if got := d.Global().Cap; got != c.wantCap {
				t.Errorf("cap %d, want %d", got, c.wantCap)
			}
			if got := r.Config().Test; got != c.wantTest {
				t.Errorf("test %q, want %q", got, c.wantTest)
			}
			if got := r.Config().Models.Plan.First(); got != c.wantPlan {
				t.Errorf("plan model %q, want %q", got, c.wantPlan)
			}
			if !strings.Contains(log, c.wantLog) {
				t.Errorf("log %q, want it to say %q", log, c.wantLog)
			}
			if n := strings.Count(log, c.wantLog); n != 1 {
				t.Errorf("said %q %d times, want once:\n%s", c.wantLog, n, log)
			}
		})
	}
}
