#!/usr/bin/env bash
set -euo pipefail

export RUNNER_TEMP
RUNNER_TEMP=$(mktemp -d)
trap 'rm -rf "$RUNNER_TEMP"' EXIT
sed -n '/^      - name: go test$/,/^          ! grep/p' .github/workflows/ci.yml |
  sed '1,/run: |/d;s/^          //' > "$RUNNER_TEMP/step"
mkdir "$RUNNER_TEMP/.github"
cp .github/go-test-summary.py "$RUNNER_TEMP/.github/"
cd "$RUNNER_TEMP"
export SUITE=packages
go mod init sample
mkdir -p internal/dispatch
echo 'package dispatch' > internal/dispatch/dispatch.go

check_failure() {
  local status=0
  bash step > log || status=$?
  test "$status" = 1
  sed -n '/^=== failures ===/,$p' log > summary
  sed -n '/^=== failed test output ===/,$p' summary > messages
  grep -q '^--- FAIL:' summary
  grep -q '^=== slowest tests ===' summary
}

cat > sample_test.go <<'GO'
package sample
import "testing"
func TestBad(t *testing.T) { t.Parallel(); t.Error("first line\nsecond line") }
func TestGroup(t *testing.T) {
    t.Run("bad", func(t *testing.T) { t.Parallel(); t.Error("child failure") })
    t.Run("good", func(t *testing.T) { t.Parallel(); t.Log("passing noise") })
}
GO
check_failure
cat summary
grep -q '^TestBad: .*first line' messages
grep -q '^TestBad: .*second line' messages
grep -q '^TestGroup/bad: .*child failure' messages
if grep -q 'passing noise' messages; then exit 1; fi

cat > sample_test.go <<'GO'
package sample
import "testing"
func TestLong(t *testing.T) {
    for i := 1; i <= 1000; i++ { t.Logf("line %d", i) }
    t.Fail()
}
GO
check_failure
wc -lc summary
tail -3 summary
grep -q 'line 1000' messages
test "$(wc -l < summary)" -lt 150
test "$(wc -c < summary)" -lt 16384
test "$(grep -c '^TestLong:' messages)" -eq 40

sed -i '/for i :=/d' sample_test.go
check_failure
grep -qx TestLong messages
(
  python3() { cat > /dev/null; return 73; }
  export -f python3
  check_failure
)

sed -i 's/t.Fail()/t.Log("success")/' sample_test.go
bash step > log
cmp log test.log
