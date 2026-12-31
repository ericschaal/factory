package beads

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// TestUpdateTextType runs Update with Text on a stand-in bd that records its
// arguments, one per line.
func TestUpdateTextType(t *testing.T) {
	cases := []struct {
		name     string
		typ      string
		wantType string // "" when no --type should be passed
	}{
		{name: "type set", typ: "epic", wantType: "epic"},
		{name: "type empty", typ: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			bin, rec := filepath.Join(dir, "bd"), filepath.Join(dir, "args")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+rec+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			u := Update{Text: &Text{Title: "A bead", Type: c.typ, Parent: "t-p"}}
			if err := (&Client{Bin: bin}).Update(t.Context(), "t-x", "eric", u); err != nil {
				t.Fatal(err)
			}
			out, err := os.ReadFile(rec)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			i := slices.Index(args, "--type")
			switch {
			case c.wantType == "" && i >= 0:
				t.Errorf("Update passed --type with type empty: %q", args)
			case c.wantType != "" && (i < 0 || i+1 >= len(args) || args[i+1] != c.wantType):
				t.Errorf("Update args %q, want --type %s", args, c.wantType)
			}
			if i := slices.Index(args, "--parent"); i < 0 || i+1 >= len(args) || args[i+1] != "t-p" {
				t.Errorf("Update args %q, want --parent t-p", args)
			}
		})
	}
}

func TestKVGet(t *testing.T) {
	for _, tt := range []struct {
		name, script string
		value        string
		found        bool
		wantErr      string
	}{
		{name: "database error", script: `echo '{"error":"invalid manifest"}'; exit 1`, wantErr: "invalid manifest"},
		{name: "error overrides missing", script: `echo '{"found":false,"error":"database locked"}'; exit 1`, wantErr: "database locked"},
		{name: "escaped diagnostic", script: `printf '%s' '{"error":"invalid \"manifest\""}'; exit 1`, wantErr: `invalid "manifest"`},
		{name: "unexpected exit", script: `echo '{"found":false}'; exit 2`, wantErr: "exit status 2"},
		{name: "missing flag on success", script: `echo '{}'`, wantErr: "missing found field"},
		{name: "diagnostic on success", script: `echo '{"error":"database locked"}'`, wantErr: "database locked"},
		{name: "missing flag", script: `echo '{}'; exit 1`, wantErr: "exit status 1"},
		{name: "failed with value", script: `echo '{"found":true,"value":"stale"}'; exit 1`, wantErr: "exit status 1"},
		{name: "unset", script: `echo '{"found":false}'; exit 1`},
		{name: "stored", script: `echo '{"found":true,"value":"saved"}'`, value: "saved", found: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "bd")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tt.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			value, found, err := (&Client{Bin: bin}).KVGet(t.Context(), "x")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("KVGet error = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if value != tt.value || found != tt.found {
				t.Errorf("KVGet = %q, %t, want %q, %t", value, found, tt.value, tt.found)
			}
		})
	}
}

func TestCloseWithResult(t *testing.T) {
	for _, tt := range []struct {
		name, output string
		want         bool
	}{
		{"closed", `[{"id":"t-x","status":"closed","labels":["needs-human"],"metadata":{"factory":{"v":1}}}]`, true},
		{"another bead", `[{"id":"t-y","status":"closed"}]`, false},
		{"unexpected status", `[{"id":"t-x","status":"open"}]`, false},
		{"unreadable", "truncated", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "bd")
			script := "#!/bin/sh\n[ \"$*\" = '--actor worker close t-x --reason done --json' ] || exit 1\necho '" + tt.output + "'\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			b, err := (&Client{Bin: bin}).CloseWithResult(t.Context(), "t-x", "worker", "done")
			if err != nil || (b != nil) != tt.want {
				t.Fatalf("close result = %+v, %v", b, err)
			}
			if b != nil && (!b.Has(NeedsHuman) || len(b.Metadata[MetaKey]) == 0) {
				t.Errorf("missing lifecycle data: %+v", b)
			}
		})
	}
}

func TestUpdateRevisionGuard(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bd")
	script := `#!/bin/sh
if [ "$*" = "update t-x --if-status open --if-revision 7807276303063335893 --status open --add-label checked" ]; then
	exit 13
fi
printf '%s\n' "$*"
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	err := (&Client{Bin: bin}).Update(t.Context(), "t-x", "", Update{
		IfStatus: StatusOpen, IfRevision: "7807276303063335893", Add: []string{"checked"},
	})
	if !errors.Is(err, ErrGuard) {
		t.Fatalf("Update with stale revision = %v, want ErrGuard", err)
	}
}

func TestMetadataUsesPrivateFile(t *testing.T) {
	dir := t.TempDir()
	pathRecord := filepath.Join(dir, "metadata-path")
	payloadRecord := filepath.Join(dir, "metadata")
	bin := filepath.Join(dir, "bd")
	script := `#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
	if [ "$1" = "--metadata" ]; then
		case "$2" in
			@*) file=${2#@} ;;
			*) echo "metadata must be an @file" >&2; exit 1 ;;
		esac
		test -n "$(find "$file" -perm 0600 -print)"
		printf '%s' "$file" >metadata-path
		cat "$file" >metadata
		echo sample-1
		exit 0
	fi
	shift
done
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("x", 300<<10)
	raw, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{Dir: dir, Bin: bin}
	check := func(t *testing.T) {
		t.Helper()
		written, err := os.ReadFile(payloadRecord)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]string
		if err := json.Unmarshal(written, &payload); err != nil {
			t.Fatal(err)
		}
		if payload[MetaKey] != text {
			t.Errorf("metadata payload length = %d, want %d", len(payload[MetaKey]), len(text))
		}
		path, err := os.ReadFile(pathRecord)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(string(path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("metadata file after command: %v, want file removed", err)
		}
	}
	t.Run("update", func(t *testing.T) {
		if err := c.Update(t.Context(), "sample-1", "", Update{State: text}); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
	t.Run("create", func(t *testing.T) {
		if _, err := c.File(t.Context(), "", Spec{Source: beadtype.Planned, Title: "Test bead", Metadata: map[string]json.RawMessage{MetaKey: raw}}); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
}

// TestShowNotFound runs Show on a stand-in bd that replays recorded output.
// testdata/show-not-found.json is the stdout of `bd show <unknown id> --json`
// at bd v1.3.4, which exits 1.
func TestShowNotFound(t *testing.T) {
	notFound, err := filepath.Abs("testdata/show-not-found.json")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		script   string
		notFound bool
		wantErr  bool
	}{
		{name: "bd reports an unknown id", script: "cat '" + notFound + "'; echo 'Issue t-x not found' >&2; exit 1", notFound: true, wantErr: true},
		{name: "empty result", script: "echo '[]'", notFound: true, wantErr: true},
		{name: "bd fails otherwise", script: "echo 'database is locked' >&2; exit 1", wantErr: true},
		{name: "bd fails with other json", script: `echo '{"error": "database is locked"}'; exit 1`, wantErr: true},
		{name: "bead exists", script: `echo '[{"id": "t-x"}]'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "bd")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+c.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			b, err := (&Client{Bin: bin}).Show(t.Context(), "t-x")
			if (err != nil) != c.wantErr {
				t.Fatalf("Show = %v, %v; want error %v", b, err, c.wantErr)
			}
			if got := errors.Is(err, ErrNotFound); got != c.notFound {
				t.Errorf("Show error %v: errors.Is(ErrNotFound) = %v, want %v", err, got, c.notFound)
			}
		})
	}
}

// TestShowDeps runs Show on a stand-in bd that replays recorded output.
// testdata/show-dep.json is the stdout of `bd show <id> --json` at bd v1.3.4
// for a bead that blocks on t-z4r.
func TestShowDeps(t *testing.T) {
	rec, err := filepath.Abs("testdata/show-dep.json")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "bd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat '"+rec+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := (&Client{Bin: bin}).Show(t.Context(), "t-zir")
	if err != nil {
		t.Fatal(err)
	}
	if b.Revision != "7807276303063335893" {
		t.Errorf("Show revision = %q, want recorded revision", b.Revision)
	}
	if want := []Dep{{DependsOn: "t-z4r", Type: "blocks"}}; !slices.Equal(b.Dependencies, want) {
		t.Errorf("Show dependencies = %+v, want %+v", b.Dependencies, want)
	}
}

// TestShowNotFoundRealBD checks the recorded outputs still match the
// installed bd.
func TestShowNotFoundRealBD(t *testing.T) {
	for _, tool := range []string{"git", "bd"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"git", "init", "-q"}, {"bd", "init", "--prefix", "t", "--quiet"}} {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	t.Cleanup(func() {
		cmd := exec.Command("bd", "dolt", "stop")
		cmd.Dir = dir
		_ = cmd.Run() // best effort: the test is over
	})
	c := &Client{Dir: dir}
	if _, err := c.Show(t.Context(), "t-nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Show(unknown id) error = %v, want ErrNotFound", err)
	}
	id, err := c.File(t.Context(), "eric", Spec{
		Source:      beadtype.Planned,
		Title:       "A bead",
		Type:        "task",
		Priority:    2,
		Description: "why",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Comment(t.Context(), id, "eric", "line one\nline two"); err != nil {
		t.Fatal(err)
	}
	if ns, err := c.Comments(t.Context(), id); err != nil || len(ns) != 1 || ns[0].Text != "line one\nline two" || ns[0].Author != "eric" {
		t.Errorf("Comments = %+v, %v", ns, err)
	}
	dep, err := c.File(t.Context(), "eric", Spec{
		Source:      beadtype.Planned,
		Title:       "Blocked bead",
		Type:        "task",
		Priority:    2,
		Description: "why",
		Deps:        []string{id},
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Show(t.Context(), dep)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Dep{{DependsOn: id, Type: "blocks"}}; !slices.Equal(b.Dependencies, want) {
		t.Errorf("Show dependencies = %+v, want %+v", b.Dependencies, want)
	}
	batch, err := c.ListByIDs(t.Context(), id, "t-nope", dep)
	if err != nil || len(batch) != 2 {
		t.Fatalf("ListByIDs = %+v, %v, want %s and %s", batch, err, id, dep)
	}
	got, want := []string{batch[0].ID, batch[1].ID}, []string{id, dep}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("ListByIDs returned %v, want %v", got, want)
	}
	if missing, err := c.ListByIDs(t.Context(), "t-nope"); err != nil || len(missing) != 0 {
		t.Fatalf("ListByIDs for a missing bead = %+v, %v", missing, err)
	}
	lastTouched, err := os.ReadFile(filepath.Join(dir, ".beads", "last-touched"))
	if err != nil || strings.TrimSpace(string(lastTouched)) != dep {
		t.Errorf("last-touched after ListByIDs = %q, %v, want %s from Show", lastTouched, err, dep)
	}
}

func TestBlockOn(t *testing.T) {
	cases := []struct {
		name      string
		existing  string // JSON output of `bd dep list --direction down --json`
		deps      []string
		failCmd   string // subcommand prefix to fail (e.g. "dep list", "dep remove", "dep add")
		wantCalls []string
		wantErr   bool
	}{
		{
			name:     "no deps calls nothing",
			existing: `[{"id":"t-1","dependency_type":"discovered-from"}]`,
		},
		{
			name:     "new dep adds blocks",
			existing: `[]`,
			deps:     []string{"t-1"},
			wantCalls: []string{
				"dep list t-2 --direction down --json",
				"--actor dispatcher dep add t-2 t-1",
			},
		},
		{
			name:     "replaces discovered-from with blocks",
			existing: `[{"id":"t-1","dependency_type":"discovered-from"}]`,
			deps:     []string{"t-1"},
			wantCalls: []string{
				"dep list t-2 --direction down --json",
				"--actor dispatcher dep remove t-2 t-1",
				"--actor dispatcher dep add t-2 t-1",
			},
		},
		{
			name:     "replaces another non-blocks link",
			existing: `[{"id":"t-1","dependency_type":"related"}]`,
			deps:     []string{"t-1"},
			wantCalls: []string{
				"dep list t-2 --direction down --json",
				"--actor dispatcher dep remove t-2 t-1",
				"--actor dispatcher dep add t-2 t-1",
			},
		},
		{
			name:     "leaves existing blocks link as is",
			existing: `[{"id":"t-1","dependency_type":"blocks"}]`,
			deps:     []string{"t-1"},
			wantCalls: []string{
				"dep list t-2 --direction down --json",
			},
		},
		{
			name:     "mixed and duplicate deps",
			existing: `[{"id":"t-1","dependency_type":"discovered-from"},{"id":"t-3","dependency_type":"blocks"}]`,
			deps:     []string{"t-1", "t-3", "t-4", "t-1"},
			wantCalls: []string{
				"dep list t-2 --direction down --json",
				"--actor dispatcher dep remove t-2 t-1",
				"--actor dispatcher dep add t-2 t-1",
				"--actor dispatcher dep add t-2 t-4",
			},
		},
		{
			name:    "dep list fails",
			deps:    []string{"t-1"},
			failCmd: "dep list",
			wantErr: true,
			wantCalls: []string{
				"dep list t-2 --direction down --json",
			},
		},
		{
			name:     "dep remove fails",
			existing: `[{"id":"t-1","dependency_type":"discovered-from"}]`,
			deps:     []string{"t-1"},
			failCmd:  "--actor dispatcher dep remove",
			wantErr:  true,
			wantCalls: []string{
				"dep list t-2 --direction down --json",
				"--actor dispatcher dep remove t-2 t-1",
			},
		},
		{
			name:     "dep add fails",
			existing: `[{"id":"t-1","dependency_type":"discovered-from"}]`,
			deps:     []string{"t-1"},
			failCmd:  "--actor dispatcher dep add",
			wantErr:  true,
			wantCalls: []string{
				"dep list t-2 --direction down --json",
				"--actor dispatcher dep remove t-2 t-1",
				"--actor dispatcher dep add t-2 t-1",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "calls.log")
			existingPath := filepath.Join(dir, "deps.json")
			if err := os.WriteFile(existingPath, []byte(c.existing), 0o644); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "bd")
			script := "#!/bin/sh\n" +
				"printf '%s\\n' \"$*\" >> '" + logPath + "'\n"
			if c.failCmd != "" {
				script += "case \"$*\" in '" + c.failCmd + "'*) echo 'boom' >&2; exit 1;; esac\n"
			}
			script += "if [ \"$1\" = \"dep\" ] && [ \"$2\" = \"list\" ]; then\n" +
				"  cat '" + existingPath + "'\n" +
				"fi\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			err := (&Client{Bin: bin}).BlockOn(t.Context(), "dispatcher", "t-2", c.deps)
			if (err != nil) != c.wantErr {
				t.Fatalf("BlockOn() error = %v, wantErr %v", err, c.wantErr)
			}
			raw, err := os.ReadFile(logPath)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			var got []string
			if calls := strings.TrimSpace(string(raw)); calls != "" {
				got = strings.Split(calls, "\n")
			}
			if !slices.Equal(got, c.wantCalls) {
				t.Errorf("bd calls =\n  %q\nwant:\n  %q", got, c.wantCalls)
			}
		})
	}
}

func TestFileSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source beadtype.Source
		labels []string
		valid  bool
	}{
		{"planned", beadtype.Planned, []string{"area:ui"}, true},
		{"empty", "", nil, false}, {"unknown", "other", nil, false}, {"by hand", beadtype.ByHand, nil, false},
		{"duplicate", beadtype.Planned, []string{beadtype.SourceLabel(beadtype.Planned)}, false},
		{"conflicting", beadtype.Planned, []string{"area:ui," + beadtype.SourceLabel(beadtype.Audit)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bd")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do if [ \"$1\" = --labels ]; then echo \"$2\"; exit; fi; shift; done\n"), 0755); err != nil {
				t.Fatal(err)
			}
			s := Spec{Title: "My bead", Source: tc.source, Labels: tc.labels}
			got, err := (&Client{Bin: bin}).File(t.Context(), "actor", s)
			if !tc.valid {
				if err == nil || !strings.Contains(err.Error(), s.Title) {
					t.Fatalf("expected error naming bead, got %v", err)
				}
				return
			}
			if err != nil || got != "area:ui,source:planned" {
				t.Errorf("labels %q, err %v", got, err)
			}
		})
	}
}
