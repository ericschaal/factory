#!/bin/bash
# Runs inside the new Docker image or private Mac clone, without provider credentials.
set -euo pipefail
work=$(mktemp -d)
trap 'rc=$?; if [[ $rc != 0 ]]; then tail -c 8192 "$work/setup.log" >&3; fi; rm -rf "$work"' EXIT
exec 3>&2 >"$work/setup.log" 2>&1
mkdir "$work/project"
cd "$work/project"
tar -xf -
export PATH="$HOME/.local/bin:$PATH"
mkdir -p "$HOME/.local/bin"
if [[ -f mise.lock ]]; then
  version=2027.1.1
  case "$(uname -sm)" in
    "Darwin arm64") target=macos-arm64; sum=8a03df461e6a39b716d9e87dd1dd82b4de5b1d4ae4cc74e161cee7195be6211b ;;
    "Linux aarch64") target=linux-arm64; sum=aae29861820db4406b3b7c821d143b162961e126039b2000b9986ad199846659 ;;
    "Linux x86_64") target=linux-x64; sum=34df67525830803a131a28ea1ea360ed02c2ce38d7c24b7a4d3388fa36783d2a ;;
    *) echo "Unsupported mise platform: $(uname -sm)" >&2; exit 1 ;;
  esac
  bin="$HOME/.local/bin/mise"
  curl -fsSL --retry 3 "https://github.com/jdx/mise/releases/download/v$version/mise-v$version-$target" -o "$bin"
  if [[ $target == macos-* ]]; then
    echo "$sum  $bin" | shasum -a 256 -c -
  else
    echo "$sum  $bin" | sha256sum -c -
  fi
  chmod +x "$bin"
  export MISE_TRUSTED_CONFIG_PATHS="$PWD" MISE_YES=1 MISE_LOCKED=1
  mise install --locked
  # Freeze the environment as well as PATH. Rustup, for example, selects
  # its compiler through RUSTUP_TOOLCHAIN.
  mise env --shell bash > "$HOME/.local/factory-env"
  . "$HOME/.local/factory-env"
fi
if [[ -n "$1" ]]; then
  bash "./$1"
fi
