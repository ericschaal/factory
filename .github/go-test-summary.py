import heapq
import json
import re
import sys
from collections import deque
from itertools import groupby, islice


TEST_LINES = 40
TRACE_LINES = 16
CRASH = ("panic:", "fatal error:")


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
    return action, event.get("Test")


def output_lines(events):
    # test2json can split a single diagnostic across multiple output events.
    parts = []
    for event in events:
        parts.append(event["Output"])
        if parts[-1].endswith("\n"):
            yield "".join(parts).removesuffix("\n")
            parts.clear()
    if parts:
        yield "".join(parts)


def collect_output(lines, output):
    # A test may print a child's panic and continue. Keep that output with
    # its test unless a Go stack follows before the next test frame.
    candidate = []
    pending = deque(maxlen=TEST_LINES)
    running = []
    listing = False
    for line in lines:
        if line.startswith(CRASH):
            output.extend(pending)
            pending.clear()
            candidate.clear()
            running.clear()
            listing = False
        elif not candidate:
            output.append(line)
            continue

        pending.append(line)
        if len(candidate) < TRACE_LINES:
            candidate.append(line)
        if re.match(r"^goroutine \d+ \[", line):
            candidate.extend(islice(lines, TRACE_LINES - len(candidate)))
            return candidate, running

        if line.strip() == "running tests:":
            listing = True
        elif listing:
            match = re.match(r"^\t\t(\S+) \([^)]+\)$", line)
            if match:
                running.append(match[1])
            else:
                listing = False

    output.extend(pending)
    return [], []


def failures(events):
    active = {}
    failed = []
    trace = []
    for (action, name), group in groupby(events, event_key):
        if action == "run":
            active[name] = deque(maxlen=TEST_LINES)
        elif name and action in ("fail", "pass", "skip"):
            output = active.pop(name, ())
            if action == "fail":
                failed.append((name, output))
        elif action == "output":
            output = active.get(name, deque(maxlen=0))
            crash, running = collect_output(output_lines(group), output)
            trace.extend(crash)
            for test in running:
                if test in active:
                    failed.append((test, active.pop(test)))
    return failed, trace


def shares(needs, budget):
    allotted = [0] * len(needs)
    remaining = len(needs)
    for index in sorted(range(len(needs)), key=needs.__getitem__):
        allotted[index] = min(needs[index], budget // remaining)
        budget -= allotted[index]
        remaining -= 1
    return allotted


def print_output(tests, trace):
    print("\n=== failed test output ===")
    trace = bounded(trace, TRACE_LINES, 3072)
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
        groups.append([f"{name}: {line}" for line in list(lines)[-limit:]] or [name])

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
