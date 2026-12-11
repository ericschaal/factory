package plugin

import (
	"encoding/json"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	factory "github.com/ericschaal/factory"
)

// skillName is a name the Agent Skills specification allows
// (https://agentskills.io/specification): lowercase letters, digits and
// single hyphens, starting and ending with a letter or digit.
var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// TestSkillsFollowTheAgentSkillsSpec checks each shipped skill's frontmatter
// against the Agent Skills specification, which every agent CLI the factory
// runs reads: only its fields, a name that matches the skill's folder, and
// a description within its limit.
func TestSkillsFollowTheAgentSkillsSpec(t *testing.T) {
	allowed := []string{"name", "description", "license", "compatibility", "metadata", "allowed-tools"}
	dirs, err := fs.ReadDir(factory.Plugin, "skills")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		t.Run(d.Name(), func(t *testing.T) {
			b, err := fs.ReadFile(factory.Plugin, path.Join("skills", d.Name(), "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			rest, ok := strings.CutPrefix(string(b), "---\n")
			fm, _, ok2 := strings.Cut(rest, "\n---\n")
			if !ok || !ok2 {
				t.Fatal("SKILL.md does not open with YAML frontmatter")
			}
			var fields map[string]any
			if err := yaml.Unmarshal([]byte(fm), &fields); err != nil {
				t.Fatal(err)
			}
			for k := range fields {
				if !slices.Contains(allowed, k) {
					t.Errorf("frontmatter field %q is not in the spec (%s)", k, strings.Join(allowed, ", "))
				}
			}
			name, _ := fields["name"].(string)
			if len(name) > 64 || !skillName.MatchString(name) || name != d.Name() {
				t.Errorf("name %q: want 1-64 lowercase letters, digits and single hyphens, matching the folder %q", name, d.Name())
			}
			desc, _ := fields["description"].(string)
			if n := utf8.RuneCountInString(desc); n == 0 || n > 1024 {
				t.Errorf("description has %d characters: want 1-1024", n)
			}
			if c, ok := fields["compatibility"].(string); ok && utf8.RuneCountInString(c) > 500 {
				t.Errorf("compatibility has more than 500 characters")
			}
		})
	}
}

// TestManifestFollowsAgentPlugins checks plugin.json against the Agent
// Plugins 1.0 specification (https://agent-plugins.org): its closed set of
// fields, the canonical $schema and a valid name. Claude Code reads its own
// manifest in .claude-plugin/, so the two must name the same plugin.
func TestManifestFollowsAgentPlugins(t *testing.T) {
	b, err := fs.ReadFile(factory.Plugin, "plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	allowed := []string{"$schema", "name", "version", "description", "author", "homepage", "repository", "license", "keywords", "extensions"}
	for k := range m {
		if !slices.Contains(allowed, k) {
			t.Errorf("field %q is not in the spec", k)
		}
	}
	if m["$schema"] != "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json" {
		t.Errorf("$schema = %v", m["$schema"])
	}
	name, _ := m["name"].(string)
	if len(name) > 64 || !regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`).MatchString(name) || strings.Contains(name, "--") || strings.Contains(name, "..") {
		t.Errorf("name %q is not a valid plugin name", name)
	}
	cb, err := fs.ReadFile(factory.Plugin, ".claude-plugin/plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var claude map[string]any
	if err := json.Unmarshal(cb, &claude); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"name", "version", "description"} {
		if claude[k] != m[k] {
			t.Errorf("%s: plugin.json has %v, .claude-plugin/plugin.json has %v", k, m[k], claude[k])
		}
	}
}
