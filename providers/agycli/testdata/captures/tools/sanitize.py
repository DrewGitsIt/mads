#!/usr/bin/env python3
"""Sanitize raw agy ACP spike captures for committing.

  sanitize.py <out-dir> <raw.jsonl>=<name.jsonl> ...

Rewrites, line by line, keeping the {"dir","msg"} JSONL shape:
  - home directories: /Users/<name> and /home/<name> (also when a streamed chunk ends
    mid-path) -> /Users/user and /home/user
  - the account's plan tier object (_meta.antigravity.tier in session results) -> placeholders
  - /usage quota lines ("Weekly Limit Remaining: ...", "resets ...") -> "<quota redacted>"
  - any e-mail address -> user@example.com
The tier capability flag in initialize (_meta.antigravity.tier: true) is kept: it is a
capability, not account data.
"""
import json
import re
import sys

HOME = re.compile(r"/(Users|home)/(?!user\b)[A-Za-z0-9._-]+")
EMAIL = re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}")
QUOTA = re.compile(r"(Weekly Limit Remaining|Daily Limit Remaining|Limit Remaining)[^\\\"]*")


def scrub_tier(obj):
    if isinstance(obj, dict):
        for k, v in list(obj.items()):
            if k == "tier" and isinstance(v, dict):
                obj[k] = {"name": "<tier name>", "id": "<tier id>", "upgradeUri": "<upgrade uri>"}
            else:
                scrub_tier(v)
    elif isinstance(obj, list):
        for v in obj:
            scrub_tier(v)


def main():
    out = sys.argv[1]
    for pair in sys.argv[2:]:
        src, name = pair.split("=", 1)
        lines = []
        for raw in open(src):
            rec = json.loads(raw)
            scrub_tier(rec)
            s = json.dumps(rec)
            s = HOME.sub(lambda m: "/%s/user" % m.group(1), s)
            s = EMAIL.sub("user@example.com", s)
            s = QUOTA.sub("<quota redacted>", s)
            lines.append(s)
        with open("%s/%s" % (out, name), "w") as f:
            f.write("\n".join(lines) + "\n")
        print(name, len(lines))


if __name__ == "__main__":
    main()
