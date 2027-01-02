package config

import (
	"fmt"
	"strconv"
	"strings"
)

type Tart struct {
	Images map[string]string `toml:"images"`
	Cap    int               `toml:"cap"`
	CPUs   int               `toml:"cpus"`
	Memory string            `toml:"memory"`
}

func defaultTart() Tart {
	return Tart{Cap: 1, CPUs: 6, Memory: "16g"}
}

func (t Tart) MemoryMB() int {
	n, ok := strings.CutSuffix(strings.ToLower(t.Memory), "g")
	size, err := strconv.Atoi(n)
	if !ok || err != nil || size < 1 || size > 1<<20 {
		return 0
	}
	return size * 1024
}

func (t Tart) check() error {
	for alias, image := range t.Images {
		if alias == "" || alias != WorkspaceName(alias) || image == "" || image != WorkspaceName(image) || strings.HasPrefix(strings.ToLower(image), "factory-ws-") || strings.HasPrefix(strings.ToLower(image), "factory-cache-") {
			return fmt.Errorf("tart.images.%s %q: expected an alias and a local template name outside factory-ws-* and factory-cache-*", alias, image)
		}
	}
	if t.Cap < 1 || t.CPUs < 1 || t.MemoryMB() == 0 {
		return fmt.Errorf("tart: positive cap, cpus and memory in GiB (such as 16g) required")
	}
	return nil
}
