package container

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// signIn is a Codex auth.json holding the refresh token token, refreshed at
// refreshed.
func signIn(token, refreshed string) string {
	return fmt.Sprintf(`{"auth_mode":"chatgpt","tokens":{"access_token":"a","refresh_token":%q},"last_refresh":%q}`, token, refreshed)
}

// codexScript runs a codex step's script as the step does, on folders of the
// test's, and returns what it printed.
func codexScript(t *testing.T, script string, params ...string) (string, error) {
	t.Helper()
	for _, tool := range []string{"sh", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
	out, err := exec.Command("sh", append([]string{"-c", script, "sh"}, params...)...).CombinedOutput()
	return string(out), err
}

// writeSignIn puts body in dir/auth.json unless it is "", and returns the file.
func writeSignIn(t *testing.T, dir, body string) string {
	t.Helper()
	file := filepath.Join(dir, "auth.json")
	if body != "" {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return file
}

// The save step replaces the volume's sign-in only with one the run
// refreshed later, and never with a file that is no sign-in.
func TestCodexSaveScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the save script calls GNU stat -c, which only the Linux container has")
	}
	const then, later = "2026-12-01T10:00:00Z", "2026-12-08T09:30:00.123456789Z"
	volume := signIn("old", then)
	ahead := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	for name, c := range map[string]struct {
		run, volume string
		saved       bool
	}{
		"newer":                     {run: signIn("new", later), volume: volume, saved: true},
		"newer by a fraction":       {run: signIn("new", "2026-12-01T10:00:01.5Z"), volume: volume, saved: true},
		"newer, offset written":     {run: signIn("new", "2026-12-08T09:30:00+00:00"), volume: volume, saved: true},
		"older":                     {run: signIn("stale", then), volume: signIn("old", later)},
		"same":                      {run: signIn("same", then), volume: volume},
		"same second":               {run: signIn("same", "2026-12-01T10:00:00.9Z"), volume: volume},
		"missing in the run":        {volume: volume},
		"missing in the volume":     {run: signIn("new", later)},
		"ahead of the clock":        {run: signIn("new", ahead), volume: volume},
		"no refresh token":          {run: `{"auth_mode":"chatgpt","tokens":{"refresh_token":""},"last_refresh":"` + later + `"}`, volume: volume},
		"an API key":                {run: `{"auth_mode":"apikey","OPENAI_API_KEY":"k"}`, volume: volume},
		"no date":                   {run: `{"tokens":{"refresh_token":"new"}}`, volume: volume},
		"not a date":                {run: signIn("new", "9999"), volume: volume},
		"not JSON":                  {run: "half a fi", volume: volume},
		"two documents":             {run: signIn("new", later) + signIn("new", later), volume: volume},
		"volume's is not a sign-in": {run: signIn("new", later), volume: "{}"},
	} {
		t.Run(name, func(t *testing.T) {
			home, auth := t.TempDir(), t.TempDir()
			writeSignIn(t, home, c.run)
			file := writeSignIn(t, auth, c.volume)
			if c.volume != "" {
				if err := os.Chmod(file, 0o640); err != nil {
					t.Fatal(err)
				}
			}
			out, err := codexScript(t, codexSaveScript, home, auth)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			saved, err := ParseCodexSave([]byte(out))
			if err != nil || saved != c.saved {
				t.Fatalf("saved = %v, %v, want %v", saved, err, c.saved)
			}
			want := c.volume
			if c.saved {
				want = c.run
			}
			got, err := os.ReadFile(file)
			if want == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("the volume got a sign-in: %q, %v", got, err)
				}
			} else if err != nil || string(got) != want {
				t.Fatalf("the volume holds %q, %v; want %q", got, err, want)
			}
			if c.saved {
				if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
					t.Errorf("the sign-in's mode: %v, %v; want the old file's", fi.Mode(), err)
				}
			}
			if left, _ := os.ReadDir(auth); len(left) > 1 || (want == "" && len(left) > 0) {
				t.Errorf("the step left files in the volume: %v", left)
			}
		})
	}
	t.Run("a link in the run", func(t *testing.T) {
		home, auth, other := t.TempDir(), t.TempDir(), t.TempDir()
		if err := os.Symlink(writeSignIn(t, other, signIn("new", later)), filepath.Join(home, "auth.json")); err != nil {
			t.Fatal(err)
		}
		file := writeSignIn(t, auth, volume)
		out, err := codexScript(t, codexSaveScript, home, auth)
		if got, _ := os.ReadFile(file); err != nil || out != "kept\n" || string(got) != volume {
			t.Errorf("save = %q, %v; the volume holds %q", out, err, got)
		}
	})
}

// The seed step copies the volume's sign-in into Codex's home, except over
// one the run refreshed later, and fails when the volume has none.
func TestCodexSeedScript(t *testing.T) {
	const then, later = "2026-12-01T10:00:00Z", "2026-12-08T09:30:00.5Z"
	owner := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	for name, c := range map[string]struct {
		run, volume string
		want        string // the home's sign-in after the seed
		err         string
	}{
		"new home":                 {volume: signIn("v", then), want: signIn("v", then)},
		"a new sign-in":            {run: signIn("r", then), volume: signIn("v", later), want: signIn("v", later)},
		"same":                     {run: signIn("r", then), volume: signIn("v", then), want: signIn("v", then)},
		"the run refreshed":        {run: signIn("r", later), volume: signIn("v", then), want: signIn("r", later)},
		"the run's is no sign-in":  {run: "{}", volume: signIn("v", then), want: signIn("v", then)},
		"no sign-in in the volume": {run: signIn("r", later), err: "sign in with factory login codex"},
	} {
		t.Run(name, func(t *testing.T) {
			auth, home := t.TempDir(), filepath.Join(t.TempDir(), "codex-home")
			writeSignIn(t, auth, c.volume)
			if c.run != "" {
				if err := os.Mkdir(home, 0o755); err != nil {
					t.Fatal(err)
				}
				writeSignIn(t, home, c.run)
				if err := os.WriteFile(filepath.Join(home, "thread"), []byte("t1"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, err := codexScript(t, codexSeedScript, auth, home, owner)
			if c.err != "" {
				if err == nil || !strings.Contains(out, c.err) {
					t.Fatalf("seed = %q, %v; want %q", out, err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			file := filepath.Join(home, "auth.json")
			if got, err := os.ReadFile(file); err != nil || string(got) != c.want {
				t.Errorf("the home's sign-in is %q, %v; want %q", got, err, c.want)
			}
			if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("the sign-in's mode: %v, %v", fi.Mode(), err)
			}
			if c.run != "" {
				if got, _ := os.ReadFile(filepath.Join(home, "thread")); string(got) != "t1" {
					t.Error("the seed lost the home's thread")
				}
			}
		})
	}
}
