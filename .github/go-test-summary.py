import json
import sys
from collections import deque


def failures(events):
    active = {}
    for event in events:
        name = event.get("Test")
        if not name:
            continue
        action = event["Action"]
        if action == "run":
            active[name] = deque(maxlen=40)
        elif action == "output" and event.get("OutputType") != "frame":
            active.setdefault(name, deque(maxlen=40)).append(event["Output"])
        elif action in ("fail", "pass", "skip"):
            output = active.pop(name, ())
            if action == "fail":
                yield name, "".join(output).rstrip("\n").splitlines()


for name, lines in failures(map(json.loads, sys.stdin)):
    if not lines:
        print(name)
    for line in lines:
        print(f"{name}: {line}")
