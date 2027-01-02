package config

import (
	"strings"
	"testing"
)

func TestTartConfig(t *testing.T) {
	for _, tt := range []struct {
		name, body, problem string
		image               string
	}{
		{"existing", "", "", ""},
		{"approved", `[tart.images]
xcode-26 = "factory-ios-26"`, "", "factory-ios-26"},
		{"invalid image", `[tart.images]
mac = "../mac"`, "image", ""},
		{"reserved image", `[tart.images]
mac = "Factory-ws-live"`, "image", ""},
		{"zero capacity", "[tart]\ncap=0", "cap", ""},
		{"bad memory", "[tart]\nmemory=\"-1g\"", "memory", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, err := readConfig(t, "[[repo]]\npath=\"/src/app\"\ntest=\"npm test\"\n"+tt.body)
			if tt.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tt.problem) {
					t.Fatalf("want %s, got %v", tt.problem, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			repo, err := g.Repo("/src/app")
			if err != nil || g.Tart.Images["xcode-26"] != tt.image || g.Tart.MemoryMB() != 16384 {
				t.Fatalf("repo=%+v tart=%+v err=%v", repo, g.Tart, err)
			}
		})
	}
}
