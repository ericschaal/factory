import heapq
import json
import re
import sys
from collections import deque


def size(line):
    return len(line.encode()) + 1


def bounded(lines, count, budget):
    kept = []
    for line in lines:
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
        if re.match(r"^panic:|^FAIL\s", line):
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


def failures(events):
    active = {}
    failed = []
    trace = []
    in_panic = running = False
    for event in events:
        name = event.get("Test")
        action = event["Action"]
        if action == "run":
            in_panic = running = False
            active[name] = deque(maxlen=40)
        elif name and action in ("fail", "pass", "skip"):
            output = active.pop(name, ())
            if action == "fail":
                failed.append((name, output))
        elif action == "output" and event.get("OutputType") != "frame":
            line = event["Output"].rstrip("\n")
            # The last test to log may have nothing to do with a goroutine panic.
            if line.startswith("panic:"):
                in_panic = True
            if not in_panic:
                if name in active:
                    active[name].append(line)
                continue

            if len(trace) < 16:
                trace.append(line)
            if line.strip() == "running tests:":
                running = True
            elif running:
                match = re.match(r"^\t\t(\S+) \([^)]+\)$", line)
                if not match:
                    running = False
                elif match[1] in active:
                    failed.append((match[1], active.pop(match[1])))
    return failed, trace


def print_output(tests, trace):
    print("\n=== failed test output ===")
    trace = bounded(trace, 16, 3072)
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

    for name, lines in tests:
        remaining = size(name) + spare // len(tests)
        tail = []
        for line in reversed(lines):
            if len(tail) == count // len(tests):
                break
            message = f"{name}: {line}"
            if size(message) > remaining:
                # A single long diagnostic can exceed even its test's whole share.
                prefix = f"{name}: ..."
                available = remaining - size(prefix)
                if not tail and available > 0:
                    tail.append(prefix + line.encode()[-available:].decode(errors="ignore"))
                break
            tail.append(message)
            remaining -= size(message)
        print(*reversed(tail or [name]), sep="\n")


with open(sys.argv[1], errors="replace") as log:
    print_lists(log)
print_output(*failures(map(json.loads, sys.stdin)))
