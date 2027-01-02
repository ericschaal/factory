package container

import "fmt"

// AuthTransferArgs uses the factory's own network helper image offline.
// The guest gets a stream, never the Docker socket or a host folder.
func AuthTransferArgs(image, volume, provider string, save bool) ([]string, error) {
	if err := checkWord("image", image); err != nil {
		return nil, err
	}
	mount, err := authMount(volume, !save)
	if err != nil {
		return nil, err
	}
	args := []string{"run", "--rm", "--network", "none", "--user", "0", "--mount", mount, "--entrypoint", "sh"}
	if save {
		if provider != "codex" {
			return nil, fmt.Errorf("cannot write back %q", provider)
		}
		script := "set -eu\numask 077\nmkdir /tmp/guest\ncat >/tmp/guest/auth.json\n" + codexSaveScript
		return append(args, "-i", image, "-c", script, "sh", "/tmp/guest", authDir), nil
	}
	var read string
	switch provider {
	case "claude":
		read = "cat /auth/token"
	case "codex":
		read = "cat /auth/auth.json"
	case "agy":
		// The sparse login database can exceed the command output limit.
		read = `test -n "$(ls -A /auth)" && tar -C /auth -czf - .`
	default:
		return nil, fmt.Errorf("unknown provider %q", provider)
	}
	return append(args, image, "-c", read), nil
}

const GuestCodexHome = WorkDir + "/" + CodexHome

// GuestCodexSeed uses the same refresh ordering as the Docker workspace.
const GuestCodexSeed = `set -eu
umask 077
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cat > "$dir/auth.json"
set -- "$dir" ` + GuestCodexHome + ` "$(id -u):$(id -g)"
` + codexSeedScript
