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
  grep -Eq '^(--- FAIL:|panic:|fatal error:)' summary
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

cat > sample_test.go <<'GO'
package sample
import (
    "fmt"
    "testing"
)
var ready = make(chan struct{})
var started = make(chan struct{})
func TestA(t *testing.T) {
    t.Parallel()
    <-started
    t.Log("child output follows")
    fmt.Println("panic: expected child output")
    for range 20 { fmt.Println("child noise") }
    close(ready)
}
func TestB(t *testing.T) {
    t.Parallel()
    close(started)
    <-ready
    t.Error("REAL MESSAGE")
}
GO
GOMAXPROCS=2 check_failure
grep -q '^TestB: .*REAL MESSAGE' messages
if grep -Eq 'expected child output|child noise' messages; then exit 1; fi

cat > sample_test.go <<'GO'
package sample
import (
    "fmt"
    "testing"
)
func TestShort(t *testing.T) {
    for i := range 19 {
        t.Run(fmt.Sprint(i), func(t *testing.T) { t.Error("short") })
    }
}
func TestDiff(t *testing.T) {
    t.Error("cause\n1\n2\n3\n4\n5\n6\n7\n8")
}
GO
check_failure
grep -q '^TestDiff: .*sample_test.go:.*cause' messages
test "$(grep -c '^TestDiff:' messages)" -eq 9

cat > sample_test.go <<'GO'
package sample
import (
    "strings"
    "testing"
)
func TestWide(t *testing.T) {
    for i := range 12 {
        t.Run(string(rune('A'+i)), func(t *testing.T) {
            t.Error("big cause", strings.Repeat("界", 320))
            t.Log("cleanup done")
        })
    }
}
GO
check_failure
test "$(grep -c '^TestWide/.*: .*big cause .*\.\.\.$' messages)" -eq 12
test "$(grep -c '^TestWide/.*: .*cleanup done' messages)" -eq 12

cat > sample_test.go <<'GO'
package sample
import (
    "strings"
    "testing"
)
func TestL(t *testing.T) { t.Error("long cause", strings.Repeat("x", 3000), "end") }
GO
check_failure
test "$(grep -c '^TestL:' messages)" -eq 1
grep -q '^TestL: .*long cause .*end$' messages

cat >> sample_test.go <<'GO'
func TestOthers(t *testing.T) {
    for range 35 {
        t.Run("other", func(t *testing.T) { t.Error(strings.Repeat("x", 400)) })
    }
}
GO
check_failure
test "$(grep -c '^TestL:' messages)" -eq 1
grep -q '^TestL: .*sample_test.go:.*long cause .*\.\.\.$' messages

cat > sample_test.go <<'GO'
package sample
import (
    "strings"
    "testing"
)
func TestL(t *testing.T) { panic("cause " + strings.Repeat("x", 5000)) }
GO
check_failure
sed '/^=== slowest tests ===/,$d' summary > markers
grep -q '^panic: cause .*\.\.\.$' markers
grep -q '^FAIL[[:space:]]sample' markers
grep -q '^--- FAIL: TestL ' markers
grep -q '^panic: cause .*\.\.\.$' messages
grep -q '^sample.TestL' messages

cat > sample_test.go <<'GO'
package sample
import (
    "sync"
    "testing"
)
func TestFatal(t *testing.T) {
    var mu sync.Mutex
    mu.Unlock()
}
GO
check_failure
sed '/^=== slowest tests ===/,$d' summary > markers
grep -q '^fatal error: .*unlock of unlocked mutex' markers
grep -q '^fatal error: .*unlock of unlocked mutex' messages
grep -q '^sample.TestFatal' messages

cat > sample_test.go <<'GO'
package sample
import (
    "fmt"
    "sync"
    "testing"
)
func TestAfterChild(t *testing.T) {
    fmt.Println("panic: child panicked")
    for range 20 { fmt.Println("child noise") }
    t.Log("before crash")
    var mu sync.Mutex
    mu.Unlock()
}
GO
check_failure
grep -q '^fatal error: .*unlock of unlocked mutex' messages
grep -q '^sample.TestAfterChild' messages
grep -q '^TestAfterChild: .*before crash' messages
if grep -q '^child noise' messages; then exit 1; fi

sed -i '/"sync"/d; /var mu sync.Mutex/d; s/mu.Unlock()/select {}/' sample_test.go
sed -i 's/-timeout=25m/-timeout=500ms/' step
check_failure
grep -q '^panic: test timed out' messages
grep -q '^TestAfterChild: panic: child panicked' messages
grep -q '^TestAfterChild: .*before crash' messages
sed -i 's/-timeout=500ms/-timeout=25m/' step

cat > sample_test.go <<'GO'
package sample
import (
    "sync"
    "testing"
)
func TestMutex(t *testing.T) {
    t.Error("mutex message")
    var mu sync.Mutex
    mu.Unlock()
}
GO
check_failure
grep -q '^TestMutex: .*mutex message' messages

cat > sample_test.go <<'GO'
package sample
import "testing"
func TestBackground(t *testing.T) {
    t.Error("background message")
    go func() { panic("bg") }()
    select {}
}
GO
check_failure
grep -q '^TestBackground: .*background message' messages
grep -qx 'panic: bg' messages

cat > sample_test.go <<'GO'
package sample
import (
    "fmt"
    "testing"
)
func child() {
    fmt.Println("panic: child\n\ngoroutine 1 [running]:\nchild.main()")
    for range 20 { fmt.Println("child noise") }
}
func TestChildStack(t *testing.T) {
    child()
    t.Error("REAL MESSAGE")
}
GO
check_failure
grep -q '^TestChildStack: .*REAL MESSAGE' messages
grep -qx 'TestChildStack: panic: child' messages

sed -i 's/TestChildStack/TestPassChild/; /t.Error/d' sample_test.go
cat >> sample_test.go <<'GO'
func TestReal(t *testing.T) { panic("real") }
GO
check_failure
grep -q '^panic: real' messages
if grep -q 'child' messages; then exit 1; fi

mkdir second
cat > second/second_test.go <<'GO'
package second
import "testing"
func TestSecond(t *testing.T) { panic("second") }
GO
check_failure
grep -q '^panic: real' messages
grep -q '^panic: second' messages
if grep -q 'child' messages; then exit 1; fi
rm second/second_test.go

cat > sample_test.go <<'GO'
package sample
import (
    "runtime/debug"
    "testing"
)
func recurse() { recurse() }
func TestStackOverflow(t *testing.T) {
    debug.SetMaxStack(64 << 10)
    recurse()
}
GO
check_failure
grep -qx 'fatal error: stack overflow' messages

summarize_log() {
  go tool test2json < test.log | python3 .github/go-test-summary.py test.log > summary
  test "$(wc -l < summary)" -lt 150
  test "$(wc -c < summary)" -lt 16384
  sed -n '/^=== failed test output ===/,$p' summary > messages
}

cat > test.log <<'LOG'
=== RUN   TestHang
    sample_test.go:5: early msg
panic: test timed out after 25m0s
	running tests:
		TestHang (25m0s)
panic: x
goroutine 7 [running]:
testing.(*M).startAlarm.func1()
FAIL	sample	1500.000s
FAIL
LOG
summarize_log
grep -q '^panic: test timed out' messages
grep -q 'TestHang (25m0s)' messages
grep -q '^TestHang: .*early msg' messages

cat > test.log <<'LOG'
package context
panic: child
goroutine 1 [running]:
child.main()
before real crash
fatal error: package crash
goroutine 7 gp=0xc0001083c0 m=4 mp=0xc00004b808 [running]:
sample.init()
FAIL	sample	0.004s
FAIL
LOG
summarize_log
grep -qx 'package context' messages
grep -qx 'before real crash' messages
grep -qx 'fatal error: package crash' messages
grep -qx 'sample.init()' messages

for i in {1..6}; do
  printf 'panic: package%d %0500d\ngoroutine 1 [running]:\npkg.init()\n' "$i" 0
  printf 'FAIL\tsample/pkg%d\t0.004s\n' "$i"
done > test.log
summarize_log
for i in {1..6}; do
  grep -q "^panic: package$i " messages
done

cat > sample_test.go <<'GO'
package sample
import (
    "fmt"
    "sync"
    "testing"
)
func TestOuter(t *testing.T) {
    fmt.Println("panic: test timed out after 1s\n\trunning tests:\n\t\tTestChild (1s)")
    fmt.Println("goroutine 1 [running]:\nchild.main()")
    t.Error("outer message")
    var mu sync.Mutex
    mu.Unlock()
}
GO
check_failure
grep -q '^fatal error: .*unlock of unlocked mutex' messages
grep -q '^TestOuter: .*outer message' messages

cat > test.log <<'LOG'
=== RUN   TestLate
    sample_test.go:5: before crash
fatal error: real crash
goroutine 1 [running]:
sample.TestLate()
panic: straggler
FAIL	sample	0.004s
FAIL
LOG
summarize_log
grep -qx 'fatal error: real crash' messages
grep -qx 'sample.TestLate()' messages
grep -q '^TestLate: .*before crash' messages

cat > sample_test.go <<'GO'
package sample
import "testing"
func TestPass(t *testing.T) {}
GO
cat > second/second_test.go <<'GO'
package second
func init() { panic("init failure") }
GO
check_failure
grep -q '^panic: init failure' messages
if grep -Eq '^(ok|\?)[[:space:]]' messages; then exit 1; fi

echo 'package empty' > empty.go
rm sample_test.go
check_failure
grep -q '^panic: init failure' messages
if grep -Eq '^(ok|\?)[[:space:]]' messages; then exit 1; fi

{
  cat <<'LOG'
=== RUN   TestHang
    sample_test.go:5: hang message
=== RUN   TestOther
    sample_test.go:9: other message
=== RUN   TestOwner
    sample_test.go:14: owner message
panic: test timed out after 25m0s
	running tests:
		TestHang (25m0s)
		TestOther (25m0s)
LOG
  for i in {1..30}; do
    printf 'goroutine %d [running]:\nsample.TestOther()\n' "$i"
  done
  cat <<'LOG'
panic: child broken pipe
goroutine 31 [running]:
child.main()
FAIL	sample	1500.000s
FAIL
LOG
} > test.log
summarize_log
grep -qx 'panic: test timed out after 25m0s' messages
grep -qx 'panic: child broken pipe' messages
grep -q '^TestHang: .*hang message' messages
grep -q '^TestOther: .*other message' messages
grep -q '^TestOwner: .*owner message' messages

cat > test.log <<'LOG'
ok created schema
? child started
panic: init failed
goroutine 1 [running]:
sample.init()
ok child finished
FAIL	sample	0.004s
FAIL
LOG
summarize_log
grep -qx 'ok created schema' messages
grep -qx '? child started' messages
grep -qx 'panic: init failed' messages
grep -qx 'ok child finished' messages

printf 'panic: %01017dok \tsplit\t0.003s\ngoroutine 1 [running]:\nsample.init()\nFAIL\tsample\t0.004s\nFAIL\n' > test.log
summarize_log
grep -q '^panic: 0.*\.\.\.$' messages
grep -qx 'sample.init()' messages

{
  printf '=== RUN   TestX\npanic: child\ngoroutine 1 [running]:\nchild.main()\n'
  for i in {1..20}; do echo 'noise'; done
  printf 'REAL MESSAGE\nfatal error: real\nFAIL\tsample\t0.004s\nFAIL\n'
} > test.log
summarize_log
grep -qx 'panic: child' messages
grep -qx 'fatal error: real' messages
grep -qx 'TestX: REAL MESSAGE' messages

cat > test.log <<'LOG'
=== RUN   TestX
panic: child
running tests:
noise
REAL MESSAGE
fatal error: real
goroutine 1 [running]:
sample.TestX()
FAIL	sample	0.004s
FAIL
LOG
summarize_log
grep -qx 'panic: child' messages
grep -qx 'fatal error: real' messages
grep -qx 'TestX: REAL MESSAGE' messages

{
  cat <<'LOG'
=== RUN   TestOne
    sample_test.go:1: first message
=== RUN   TestTwo
    sample_test.go:2: second message
=== RUN   TestWriter
    sample_test.go:3: writer message
panic: timeout one
	running tests:
		TestOne (1s)
goroutine 1 [running]:
panic: timeout two
	running tests:
		TestTwo (2s)
LOG
  for i in {2..60}; do printf 'goroutine %d [running]:\n' "$i"; done
  printf 'after final excerpt\nFAIL\tsample\t2.004s\nFAIL\n'
} > test.log
summarize_log
grep -qx 'panic: timeout one' messages
grep -qx 'panic: timeout two' messages
grep -q '^TestOne: .*first message' messages
grep -q '^TestTwo: .*second message' messages
grep -q '^TestWriter: .*writer message' messages
grep -qx 'TestWriter: after final excerpt' messages
