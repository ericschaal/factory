import heapq
import json
import re
import sys
from collections import deque
from itertools import groupby


TEST_LINES = 40
TRACE_LINES = 16
CRASH = ("panic:", "fatal error:")
RESULTS = ("fail", "pass", "skip")


def size(line):
    return len(line.encode()) + 1


def shorten(line, limit):
    if size(line) <= limit:
        return line
    return line.encode()[:limit - size("...")].decode(errors="ignore") + "..."


def bounded(lines, count, budget):
    kept = []
    for line in lines:
        line = shorten(line, 500)
        if len(kept) == count or size(line) > budget:
            break
        kept.append(line)
        budget -= size(line)
    while len(kept) < len(lines):
        notice = f"{len(lines) - len(kept)} more omitted"
        if len(kept) < count and size(notice) <= budget:
            kept.append(notice)
            break
        if not kept:
            break
        budget += size(kept.pop())
    return kept


def print_lists(log):
    urgent, top, children, timings = [], [], [], []
    race = False
    for row in log:
        line = row.rstrip("\n")
        if line.startswith(CRASH) or re.match(r"^FAIL\s", line):
            urgent.append(line)
        elif "WARNING: DATA RACE" in line:
            race = True
        elif line.startswith("--- FAIL:"):
            top.append(line)
        elif re.match(r"^\s+--- FAIL:", line):
            children.append(line)
        match = re.match(r"^\s*--- (?:PASS|FAIL): .* \(([0-9]+(?:\.[0-9]+)?)s\)$", line)
        if match:
            timings.append((float(match[1]), line))

    if race:
        urgent.append("WARNING: DATA RACE")
    markers = urgent + top + children
    print("\n=== failures ===")
    print(*bounded(markers or ["no failure markers in the log"], 25, 2500), sep="\n")
    print("\n=== slowest tests ===")
    slowest = [line for _, line in heapq.nlargest(15, timings)]
    print(*bounded(slowest, 15, 2500), sep="\n")


def event_key(event):
    action = "frame" if event.get("OutputType") == "frame" else event["Action"]
    name = event.get("Test")
    if not name and action in ("frame", "output"):
        if action == "frame" and event["Output"].startswith("FAIL"):
            action = "package-fail"
        elif re.match(r"^(?:ok +\t\S+\t|\? +\t\S+\t\[no test files\])", event["Output"]):
            action = "frame"
    return action, name


def complete_events(events):
    # test2json can split a line at text resembling a package result.
    parts = []
    first = None
    for event in events:
        if parts and (event["Action"] != "output" or event.get("Test") != first.get("Test")):
            yield first | {"Output": "".join(parts)}
            parts.clear()
        if event["Action"] != "output":
            yield event
            continue
        if not parts:
            first = event
        parts.append(event["Output"])
        if parts[-1].endswith("\n"):
            yield first | {"Output": "".join(parts)}
            parts.clear()
    if parts:
        yield first | {"Output": "".join(parts)}


def collect_output(lines, output):
    excerpts = []
    running = []
    listing = False
    context = None
    for line in lines:
        if line.startswith(CRASH):
            if not excerpts:
                context = output.copy()
                # A long stack must not evict all the diagnostics preceding it.
                tail = deque(maxlen=TEST_LINES - min(len(context), TEST_LINES // 2))
            else:
                # Lines between headers can include the owner's failure message.
                tail.extend(excerpts[-1])
                tail.extend(overflow)
                if not any(row.startswith("goroutine ") or row.strip() == "running tests:"
                           for row in excerpts[-1]):
                    del excerpts[-1][1:]
            overflow = deque(maxlen=TEST_LINES)
            excerpts.append([])

        output.append(line)
        if not excerpts:
            continue
        if len(excerpts[-1]) < TRACE_LINES:
            excerpts[-1].append(line)
        else:
            overflow.append(line)

        if line.strip() == "running tests:":
            listing = True
        elif listing:
            match = re.match(r"^\t\t(\S+) \([^)]+\)$", line)
            if match:
                running.append(match[1])
            else:
                listing = False

    if excerpts:
        tail.extend(overflow)
        context.extend(tail)
    return excerpts, running, context


def failures(events):
    active = {}
    failed = []
    traces = []
    candidate = None
    for (action, name), group in groupby(complete_events(events), event_key):
        # test2json can emit deferred test results between a panic and
        # the package result. A new test frame means the process continued.
        if candidate and action not in RESULTS:
            owner, output, excerpts, running, context = candidate
            if action == "package-fail":
                output.clear()
                output.extend(context)
                traces.extend(excerpts)
                for test in [owner, *running]:
                    if test in active:
                        failed.append((test, active.pop(test)))
                if not owner and output:
                    failed.append(("", output))
            candidate = None

        if action == "package-fail":
            active.clear()
        elif action == "run":
            active[name] = deque(maxlen=TEST_LINES)
        elif name and action in RESULTS:
            output = active.pop(name, ())
            if action == "fail":
                failed.append((name, output))
        elif action == "output":
            output = active.get(name, deque(maxlen=TEST_LINES))
            lines = (event["Output"].removesuffix("\n") for event in group)
            excerpts, running, context = collect_output(lines, output)
            if excerpts:
                candidate = name, output, excerpts, running, context
    return failed, traces


def shares(needs, budget):
    allotted = [0] * len(needs)
    remaining = len(needs)
    for index in sorted(range(len(needs)), key=needs.__getitem__):
        allotted[index] = min(needs[index], budget // remaining)
        budget -= allotted[index]
        remaining -= 1
    return allotted


def trace_lines(traces):
    if len(traces) > TRACE_LINES:
        return bounded([trace[0] for trace in traces], TRACE_LINES, 3072)
    limits = shares([len(trace) for trace in traces], TRACE_LINES)
    groups = [
        [shorten(line, 500) for line in trace[:limit]]
        for trace, limit in zip(traces, limits)
    ]
    budgets = shares([sum(map(size, group)) for group in groups], 3072)
    lines = []
    for group, budget in zip(groups, budgets):
        header = shorten(group[0], budget)
        lines.append(header)
        remaining = budget - size(header)
        lines.extend(bounded(group[1:], len(group) - 1, remaining))
    return lines


def print_output(tests, traces):
    print("\n=== failed test output ===")
    trace = trace_lines(traces)
    for line in trace:
        print(line)
    count = 100 - len(trace)
    budget = 10240 - sum(map(size, trace))

    # Reserve names first, then divide the remaining space among the messages.
    names = [name for name, _ in tests]
    spare = budget - sum(map(size, names))
    if len(names) > count or spare < 0:
        print(*bounded(names, count, budget), sep="\n")
        return

    limits = shares([max(1, len(lines)) for _, lines in tests], count)
    groups = []
    for (name, lines), limit in zip(tests, limits):
        prefix = f"{name}: " if name else ""
        groups.append([prefix + line for line in list(lines)[-limit:]] or [name])

    needs = [sum(map(size, group)) - size(name) for name, group in zip(names, groups)]
    for name, group, extra in zip(names, groups, shares(needs, spare)):
        remaining = size(name) + extra
        tail = []
        for message in reversed(group):
            if size(message) > remaining:
                if remaining >= size(f"{name}: ..."):
                    tail.append(shorten(message, remaining))
                break
            tail.append(message)
            remaining -= size(message)
        print(*reversed(tail or [name]), sep="\n")


with open(sys.argv[1], errors="replace") as log:
    print_lists(log)
print_output(*failures(map(json.loads, sys.stdin)))
