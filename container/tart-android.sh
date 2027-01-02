#!/bin/bash
# Run in a signed-out Tart template with a licensed Android SDK and Zulu JDK 17.
set -euo pipefail
test "$(uname -sm)" = "Darwin arm64"
test "$HOME" = /Users/admin
test -w /factory
test ! -e /work/repo
test -s "$HOME/Library/Android/sdk/licenses/android-sdk-license"
cat > /factory/environment <<'ENV'
export JAVA_HOME=/Library/Java/JavaVirtualMachines/zulu-17.jdk/Contents/Home
export ANDROID_HOME="$HOME/Library/Android/sdk"
export PATH="$PATH:$ANDROID_HOME/cmdline-tools/24/bin:$ANDROID_HOME/platform-tools:$ANDROID_HOME/emulator"
ENV
. /factory/environment
"$JAVA_HOME/bin/java" -version
adb version
export ANDROID_AVD_HOME="$HOME/.android/avd"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
download() {
  curl -fsSL --retry 3 "https://dl.google.com/android/repository/$1" -o "$work/archive.zip"
  echo "$2  $work/archive.zip" | shasum -a 256 -c -
  unzip -q "$work/archive.zip" -d "$work"
}

# The Mac guest cannot use nested hardware acceleration. This preview
# includes the software CPU backend needed to boot the ARM system image.
engine="$ANDROID_HOME/emulators/17269585"
if [[ ! -x "$engine/emulator" ]]; then
  download emulator_darwin_aarch64-17269585.zip 0bb8f0d21181e303bb3fa0471c9a279740851ab47e060a8f41a72eaab83d0263
  mkdir -p "$ANDROID_HOME/emulators"
  mv "$work/emulator" "$engine"
fi
system="$ANDROID_HOME/system-images/android-37.0/default"
if [[ ! -f "$system/arm64-v8a/system.img" ]]; then
  download sys-img/android/arm64-v8a-37.0_r06.zip ffccd67f6e26b1f4911854ba4e8510b2990ab6c71af33f71864d38bf5d80c57e
  mkdir -p "$system"
  mv "$work/arm64-v8a" "$system/"
fi
test -x "$engine/bin/qemu-system-aarch64"
test -f "$system/arm64-v8a/system.img"
mkdir -p "$ANDROID_AVD_HOME/Factory37.avd"
cat > "$ANDROID_AVD_HOME/Factory37.ini" <<INI
avd.ini.encoding=UTF-8
path=$ANDROID_AVD_HOME/Factory37.avd
path.rel=avd/Factory37.avd
target=android-37
INI
cat > "$ANDROID_AVD_HOME/Factory37.avd/config.ini" <<'INI'
AvdId=Factory37
avd.ini.displayname=Factory37
image.sysdir.1=system-images/android-37.0/default/arm64-v8a/
target=android-37
tag.id=default
tag.display=Default
abi.type=arm64-v8a
hw.cpu.arch=arm64
hw.ramSize=2048
hw.cpu.ncore=4
disk.dataPartition.size=4G
hw.lcd.width=720
hw.lcd.height=1280
hw.lcd.density=320
INI
cat > "$HOME/.local/bin/android-boot" <<'BOOT'
#!/bin/bash
set -eu
export ANDROID_SDK_ROOT="$ANDROID_HOME" ANDROID_AVD_HOME="$HOME/.android/avd"
export ANDROID_I_WANT_MY_TCG=yes
exec "$ANDROID_HOME/emulators/17269585/emulator" -avd Factory37 -accel off -gpu lavapipe -no-window -no-audio -no-boot-anim -cores 4 -memory 2048 -no-metrics "$@"
BOOT
chmod +x "$HOME/.local/bin/android-boot"
emulator -list-avds | grep -Fx Factory37
sync
