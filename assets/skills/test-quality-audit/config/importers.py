# importers.py TARGET: every vitest file under src/ and electron/ that imports
# TARGET (relative imports, dynamic imports and vi.mock), one per line. Run
# with cwd=ui/ and `python3 -I`. Give Stryker all of them, not only the
# namesake test: conversationItems.ts had 9 importing test files.
import os, re, sys

target = os.path.normpath(sys.argv[1])
stem = target.rsplit(".", 1)[0]
pat = re.compile(r"""from\s+["'](\.[^"']+)["']|import\(["'](\.[^"']+)["']\)|vi\.mock\(["'](\.[^"']+)["']""")
for root in ("src", "electron"):
    for dp, _, fs in os.walk(root):
        for f in fs:
            if not re.search(r"\.test\.tsx?$", f):
                continue
            p = os.path.join(dp, f)
            with open(p, encoding="utf-8") as fh:
                s = fh.read()
            for m in pat.finditer(s):
                spec = next(g for g in m.groups() if g)
                if os.path.normpath(os.path.join(dp, spec)) in (stem, target):
                    print(p)
                    break
