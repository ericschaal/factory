package container

import (
	"slices"
	"strings"
	"testing"
)

func TestTartAuth(t *testing.T) {
	for _, provider := range []string{"claude", "codex", "agy"} {
		for _, save := range []bool{false, true} {
			args, err := AuthTransferArgs("helper", "factory-"+provider, provider, save)
			if save && provider != "codex" {
				if err == nil {
					t.Errorf("%s can write back", provider)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			mount := slices.Index(args, "--mount")
			if mount < 0 || strings.HasSuffix(args[mount+1], ",readonly") == save || !strings.Contains(strings.Join(args, " "), "--network none") || slices.Contains(args, "-i") != save {
				t.Errorf("wrong transfer %q", args)
			}
		}
	}
	for _, name := range []string{"", "x,dst=/etc", "--help"} {
		if _, err := AuthTransferArgs("helper", name, "codex", false); err == nil {
			t.Errorf("unsafe volume %q", name)
		}
	}
}
