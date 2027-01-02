package tart

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type Disk struct {
	Name    string
	Running bool
}

func List(ctx context.Context) ([]Disk, error) {
	b, err := Command(ctx, "list", "--source", "local", "--format", "json")
	if err != nil {
		return nil, err
	}
	var disks []Disk
	if err := json.Unmarshal(b, &disks); err != nil {
		return nil, fmt.Errorf("tart list: %w", err)
	}
	return disks, nil
}

func CheckImage(ctx context.Context, image string) error {
	if !localName.MatchString(image) || strings.HasPrefix(strings.ToLower(image), "factory-ws-") {
		return fmt.Errorf("not a local Tart template: %q", image)
	}
	disks, err := List(ctx)
	if err != nil {
		return err
	}
	for _, d := range disks {
		if d.Name == image {
			if d.Running {
				return fmt.Errorf("stop Tart template %q before cloning it", image)
			}
			return nil
		}
	}
	return fmt.Errorf("no local Tart template %q: prepare it first (docs/containers.md)", image)
}

// Identity changes on replacement, even when the new clone has the old name.
func Identity(ctx context.Context, image string) (string, error) {
	if err := CheckImage(ctx, image); err != nil {
		return "", err
	}
	b, err := Command(ctx, "get", image, "--format", "json")
	if err != nil {
		return "", err
	}
	var info struct{ MACAddress string }
	if err := json.Unmarshal(b, &info); err != nil {
		return "", err
	}
	if info.MACAddress == "" {
		return "", fmt.Errorf("missing identity for %s", image)
	}
	return image + "@" + info.MACAddress, nil
}

func Clone(ctx context.Context, image, name string) error {
	if err := CheckImage(ctx, image); err != nil {
		return err
	}
	if !localName.MatchString(name) || !strings.HasPrefix(name, "factory-ws-") {
		return fmt.Errorf("invalid Tart workspace %q", name)
	}
	_, err := Command(ctx, "clone", image, name)
	return err
}

func Configure(ctx context.Context, name string, cpus, memoryMB int) error {
	_, err := Command(ctx, "set", name, "--cpu", strconv.Itoa(cpus), "--memory", strconv.Itoa(memoryMB))
	return err
}
