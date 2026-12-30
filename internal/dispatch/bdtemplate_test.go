package dispatch

import (
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The end-to-end tests run bd in server mode (--proxied-server): each call
// talks to a running dolt sql-server, about 0.1s instead of about 1s for the
// embedded engine, which opens the database on every call. `bd init` still
// takes seconds, so it runs once into a template and each test copies it.

var bdTemplate struct {
	once sync.Once
	dir  string
	err  error
}

const fixtureActor = "factory-test"

func TestMain(m *testing.M) {
	if os.Getenv(testDoorEnv) != "" {
		serveTestDoor()
		return
	}
	if err := os.Setenv("BEADS_ACTOR", fixtureActor); err != nil {
		panic(err)
	}
	// The end-to-end tests run in parallel, so each keeps its control state
	// in Dispatcher.Control rather than under $FACTORY_HOME. Anything still
	// reading the home finds an empty one, never the live factory's.
	home, err := os.MkdirTemp("", "factory-home-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("FACTORY_HOME", home); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(home)
	if bdTemplate.dir != "" {
		os.RemoveAll(bdTemplate.dir)
	}
	os.Exit(code)
}

// initBeads gives repo a fresh beads database with prefix t, and stops its
// dolt server when the test ends.
func initBeads(t *testing.T, repo string) {
	t.Helper()
	bdTemplate.once.Do(func() {
		dir, err := os.MkdirTemp("", "factory-bd-template-")
		if err != nil {
			bdTemplate.err = err
			return
		}
		bdTemplate.dir = dir
		for _, args := range [][]string{
			{"git", "init", "-q"},
			{"bd", "init", "--prefix", "t", "--quiet", "--proxied-server"},
			{"bd", "dolt", "stop"},
		} {
			cmd := exec.Command(args[0], args[1:]...)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				bdTemplate.err = &templateErr{strings.Join(args, " "), err, out}
				return
			}
		}
	})
	if bdTemplate.err != nil {
		t.Fatal(bdTemplate.err)
	}
	if err := copyBeads(filepath.Join(bdTemplate.dir, ".beads"), filepath.Join(repo, ".beads")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd := exec.Command("bd", "dolt", "stop")
		cmd.Dir = repo
		_ = cmd.Run() // best effort: the test is over
	})
}

type templateErr struct {
	cmd string
	err error
	out []byte
}

func (e *templateErr) Error() string { return e.cmd + ": " + e.err.Error() + "\n" + string(e.out) }

// copyBeads copies a stopped beads workspace, leaving out the server's
// runtime files (pids, locks, secret, logs) and its dolt config, which holds
// the port bd chose for the template: copies sharing it would race for it,
// and a bd could reach another test's server. Without it, bd picks a port
// for each copy.
func copyBeads(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		name := d.Name()
		if strings.HasSuffix(name, ".pid") || strings.HasSuffix(name, ".lock") || strings.HasSuffix(name, ".log") || name == "proxy.secret" ||
			rel == filepath.Join("dolt", "config.yaml") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, in); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	})
}
