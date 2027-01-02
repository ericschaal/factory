#!/bin/bash
# Pipe into a fresh Cirrus Labs Xcode guest with tart exec -i, then reboot it.
set -euo pipefail
export LANG=en_US.UTF-8
export PATH="$HOME/.local/bin:$HOME/.rbenv/shims:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
test "$(uname -m)" = arm64
test "$HOME" = /Users/admin
xcodebuild -version
if ! xcrun simctl list runtimes available | grep '^iOS '; then
  xcodebuild -downloadPlatform iOS
fi
xcrun simctl list devices available | grep 'iPhone'
node --version
jq --version
pod --version
# Some projects pin major.minor while rbenv requires the installed patch.
ruby_version=$(rbenv global)
minor=${ruby_version%.*}
if [[ "$ruby_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && ! -e "$HOME/.rbenv/versions/$minor" ]]; then
  ln -s "$ruby_version" "$HOME/.rbenv/versions/$minor"
fi
RBENV_VERSION="$minor" pod --version

# The sealed system volume needs synthetic links for the shared workspace scripts.
mkdir -p "$HOME"/{factory,work,.local/bin}
if ! grep -qs '^factory[[:space:]]' /etc/synthetic.conf; then
  printf 'factory\tUsers/admin/factory\nwork\tUsers/admin/work\nmirror\tVolumes/My Shared Files/mirror\n' | sudo -n tee -a /etc/synthetic.conf
fi
git config --global safe.directory '/Volumes/My Shared Files/mirror'
npm install -g --prefix "$HOME/.local" --no-fund --no-audit @openai/codex@0.174.0 @anthropic-ai/claude-code@2.1.336 xcodebuildmcp@2.7.0
ln -sf ../lib/node_modules/xcodebuildmcp/bundled/axe "$HOME/.local/bin/axe"
curl -fsSL https://antigravity.google/cli/install.sh | bash
codex --version
claude --version
agy --version
axe --help >/dev/null
sync
