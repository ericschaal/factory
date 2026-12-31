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
  grep -Eq '^(--- FAIL:|panic:)' summary
  test "$(wc -l < summary)" -lt 150
  test "$(wc -c < summary)" -lt 16384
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
test "$(grep -c '^TestLong:' messages)" -eq 40

sed -i '/for i :=/d' sample_test.go
check_failure
grep -qx TestLong messages
(
  go() {
    if [[ $1 == tool ]]; then return 73; fi
    command go "$@"
  }
  export -f go
  check_failure
  test "$(wc -l < messages)" -eq 1
)
(
  python3() { cat > /dev/null; return 73; }
  export -f python3
  status=0
  bash step > log || status=$?
  test "$status" = 1
)

sed -i 's/t.Fail()/t.Log("success")/' sample_test.go
bash step > log
cmp log test.log

cat > sample_test.go <<'GO'
package sample
import "testing"
func noisy(t *testing.T) {
    for i := 1; i <= 46; i++ { t.Logf("%080d line %d", i, i) }
    t.Fail()
}
func TestA(t *testing.T) { noisy(t) }
func TestB(t *testing.T) { noisy(t) }
func TestC(t *testing.T) { noisy(t) }
func TestD(t *testing.T) { noisy(t) }
GO
check_failure
for name in TestA TestB TestC TestD; do
  grep -q "^$name: .*line 46$" messages
done

cat > sample_test.go <<'GO'
package sample
import (
    "fmt"
    "testing"
)
func TestMany(t *testing.T) {
    for i := range 30 {
        t.Run(fmt.Sprint(i), func(t *testing.T) { t.Fail() })
        fmt.Println("WARNING: DATA RACE")
    }
}
func TestLast(t *testing.T) { t.Error("last failure") }
func TestCrash(t *testing.T) {
    go func() { panic("the cause") }()
    select {}
}
GO
check_failure
sed '/^=== slowest tests ===/,$d' summary > markers
grep -qx 'panic: the cause' markers
grep -q '^--- FAIL: TestLast ' markers
grep -q '^FAIL[[:space:]]sample' markers
test "$(grep -c 'WARNING: DATA RACE' markers)" -eq 1
grep -q 'more omitted' markers
grep -qx 'panic: the cause' messages
grep -q '^sample.TestCrash' messages

cat > sample_test.go <<'GO'
package sample
import "testing"
func TestHang(t *testing.T) {
    t.Parallel()
    t.Run("paused", func(t *testing.T) {
        t.Log("paused noise")
        t.Parallel()
    })
    t.Error("early msg")
    select {}
}
GO
sed -i 's/-timeout=25m/-timeout=500ms/' step
check_failure
grep -q '^panic: test timed out' messages
grep -q 'running tests:' messages
grep -q '^TestHang: .*early msg' messages
if grep -q 'paused noise' messages; then exit 1; fi
sed -i 's/-timeout=500ms/-timeout=25m/' step

cat > sample_test.go <<'GO'
package sample
import (
    "fmt"
    "testing"
)
func TestOverflow(t *testing.T) {
    for i := range 120 {
        t.Run(fmt.Sprint(i), func(t *testing.T) { t.Fail() })
    }
}
GO
check_failure
grep -qx '22 more omitted' messages
