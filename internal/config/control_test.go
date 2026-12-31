package config

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A control file written before limits were per provider still loads, with
// no limit.
func TestLoadControlOldLimit(t *testing.T) {
	p := ControlFile(filepath.Join(t.TempDir(), "state.json"))
	if err := os.WriteFile(string(p), []byte(`{"cap": 8, "paused": false, "limit_until": "2026-12-03T12:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Limits) != 0 {
		t.Errorf("got %+v", c)
	}
}

// A control file written when limits were keyed by provider still loads:
// each is a limit on the whole provider, with no model.
func TestLoadControlProviderLimits(t *testing.T) {
	p := ControlFile(filepath.Join(t.TempDir(), "state.json"))
	if err := os.WriteFile(string(p), []byte(`{"cap": 2, "paused": false, "limits": {"claude": "2026-12-03T12:00:00Z", "agy": "2026-12-03T13:00:00Z"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Limit{
		"claude": {Until: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)},
		"agy":    {Until: time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC)},
	}
	if !reflect.DeepEqual(c.Limits, want) {
		t.Errorf("limits %+v, want %+v", c.Limits, want)
	}
}

// A limit keeps its scope, reset, model and quota's models through the file.
func TestControlLimitRoundTrip(t *testing.T) {
	p := ControlFile(filepath.Join(t.TempDir(), "state.json"))
	want := map[string]Limit{"agy:Gemini Models": {Until: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC), Model: "agy:gemini-4-neon-low", Models: []string{"gemini-4-neon", "gemini-4-carbon"}}}
	if _, err := p.Update(func(c *Control) { c.Limits = want }); err != nil {
		t.Fatal(err)
	}
	c, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Limits, want) {
		t.Errorf("limits %+v, want %+v", c.Limits, want)
	}
}

// Concurrent updates from goroutines lose no write.
func TestUpdateControlConcurrent(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	if _, err := DefaultControl().Update(func(c *Control) { *c = Control{} }); err != nil {
		t.Fatal(err)
	}
	const n = 50
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := DefaultControl().Update(func(c *Control) { c.Refine = append(c.Refine, "r") })
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	c, err := DefaultControl().Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Refine) != n {
		t.Errorf("%d writes after %d updates", len(c.Refine), n)
	}
}

// An update whose change panics or whose save fails releases the lock, so the
// next update does not block.
func TestUpdateControlReleasesLock(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"panic": func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			_, _ = DefaultControl().Update(func(*Control) { panic("boom") })
		},
		"save fails": func(t *testing.T) {
			// A directory in the temp file's place makes writing it fail.
			tmp := string(DefaultControl()) + ".tmp"
			if err := os.MkdirAll(tmp, 0o755); err != nil {
				t.Fatal(err)
			}
			_, err := DefaultControl().Update(func(*Control) {})
			if err == nil || !strings.Contains(err.Error(), tmp) {
				t.Errorf("got %v, want an error writing %s", err, tmp)
			}
			if err := os.Remove(tmp); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("FACTORY_HOME", t.TempDir())
			fail(t)
			done := make(chan error, 1)
			go func() {
				_, err := DefaultControl().Update(func(c *Control) { c.Paused = true })
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("next update still waits for the lock")
			}
		})
	}
}

// updateChildEnv makes TestUpdateControlChild run, as a child of
// TestUpdateControlProcesses.
const updateChildEnv = "FACTORY_TEST_UPDATE_CHILD"

// Updates from other processes and from this one, on the same file, lose no
// write.
func TestUpdateControlProcesses(t *testing.T) {
	t.Setenv("FACTORY_HOME", t.TempDir())
	if _, err := DefaultControl().Update(func(c *Control) { *c = Control{} }); err != nil {
		t.Fatal(err)
	}
	const procs, each = 3, 20
	var wg sync.WaitGroup
	for range procs {
		cmd := exec.Command(os.Args[0], "-test.run=^TestUpdateControlChild$")
		cmd.Env = append(os.Environ(), updateChildEnv+"="+strconv.Itoa(each))
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("child: %v\n%s", err, out)
			}
		}()
	}
	for range each {
		if _, err := DefaultControl().Update(func(c *Control) { c.Refine = append(c.Refine, "r") }); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	c, err := DefaultControl().Load()
	if err != nil {
		t.Fatal(err)
	}
	if want := (procs + 1) * each; len(c.Refine) != want {
		t.Errorf("%d writes after %d updates", len(c.Refine), want)
	}
}

// TestUpdateControlChild writes to the control state $FACTORY_TEST_UPDATE_CHILD times
// when TestUpdateControlProcesses starts it; otherwise it skips.
func TestUpdateControlChild(t *testing.T) {
	n, err := strconv.Atoi(os.Getenv(updateChildEnv))
	if err != nil {
		t.Skip("run by TestUpdateControlProcesses")
	}
	for range n {
		if _, err := DefaultControl().Update(func(c *Control) { c.Refine = append(c.Refine, "r") }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestControlUpdateContextCancelsWhileLocked(t *testing.T) {
	ctrl := ControlFile(filepath.Join(t.TempDir(), "state.json"))
	unlock, err := ctrl.lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := ctrl.UpdateContext(ctx, func(*Control) { t.Error("updated while another caller held the lock") }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("UpdateContext = %v, want deadline exceeded", err)
	}
}
