package tart

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Check runs before a model sees the guest. The runtime belongs in the
// template so the next independent clone benefits from the download too.
func (m *Machine) Check(ctx context.Context) (string, error) {
	const script = `set -eu
[ "$(uname)" = Darwin ] && [ -w /factory ] && [ -w /work ] || { echo "run container/tart-setup.sh in the template and reboot" >&2; exit 1; }
for tool in git jq codex claude agy axe; do
  command -v "$tool" >/dev/null || { echo "missing $tool in the Tart template" >&2; exit 1; }
done
sw_vers -productVersion
xcodebuild -version
axe --version
xcrun simctl list -j devices available | jq -er '[.devices[][] | select(.deviceTypeIdentifier | startswith("com.apple.CoreSimulator.SimDeviceType.iPhone"))][0].name // empty' || { echo "no available iPhone, install the iOS simulator runtime in the template" >&2; exit 1; }`
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var b strings.Builder
	if err := m.Exec(ctx, nil, &b, 4096, "sh", "-c", script); err != nil {
		return "", fmt.Errorf("checking %s: %w", m.Name, err)
	}
	return strings.Join(strings.Fields(b.String()), " "), nil
}

// Diagnose never boots or changes the shared template.
func Diagnose(ctx context.Context, image string, cpus, memoryMB int) (version string, err error) {
	name := fmt.Sprintf("factory-ws-doctor-%s", rand.Text())
	if err := Clone(ctx, image, name); err != nil {
		return "", err
	}
	defer func() {
		_, remove := Command(context.Background(), "delete", name)
		err = errors.Join(err, remove)
	}()
	if err := Configure(ctx, name, cpus, memoryMB); err != nil {
		return "", err
	}
	network, err := BuildNetwork(ctx)
	if err != nil {
		return "", err
	}
	m, err := Boot(ctx, name, "", network)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, m.Stop()) }()
	return m.Check(ctx)
}
