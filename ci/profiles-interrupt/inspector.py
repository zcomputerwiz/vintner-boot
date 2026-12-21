#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-2.0-or-later
"""Evaluates the power-cut cases of the profiles layout (ci/profiles-interrupt/run.sh)."""
import argparse, importlib.util, json, os, re, sys

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("profiles_inspector", os.path.join(HERE, "..", "profiles", "inspector.py"))
P = importlib.util.module_from_spec(spec)
spec.loader.exec_module(P)

COUNTER = re.compile(r"\+\d+(-\d+)?(?=\.(conf|efi)$)")
BAD_HEALTH = ("untracked", "unlisted", "foreign", "missing files", "no STATUS_JSON")


def norm(name):
    return COUNTER.sub("", name)


def gen_of(name):
    m = re.match(r"vintner(?:_variant)?-os-(\d+)", name)
    return int(m.group(1)) if m else None


def health(path):
    if not os.path.isfile(path):
        return ["no STATUS_JSON"]
    m = re.search(r"^STATUS_JSON:[ \t]*(\{.*\})\s*$", P.clean(open(path, errors="replace").read()), re.M)
    return json.loads(m.group(1)).get("health", []) if m else ["no STATUS_JSON"]


def selected_gen(sel):
    m = re.fullmatch(r"vintner-os-(\d+)\.(conf|efi)", sel or "")
    return int(m.group(1)) if m else None


def evaluate(a):
    rows = []

    def row(id_, ok, evidence):
        rows.append((id_, a.case, "PASS" if ok else "FAIL", evidence))

    def load(n):
        p = os.path.join(a.out, f"snap-{a.case}-{n}.json")
        return json.load(open(p)) if os.path.isfile(p) else {}

    pre, op, b1, rop, b2 = (load(n) for n in ("pre", "op", "b1", "rop", "b2"))
    log = lambda n: os.path.join(a.out, f"{a.case}-{n}.log")

    # R1: the power was cut where the case says.
    text = ""
    for p in (log("op"), log("op") + ".dbg"):
        if os.path.isfile(p):
            text += P.clean(open(p, errors="replace").read())
    row("R1", f"vintner-testpoint: {a.testpoint}" in text and "=== OP EXIT" not in text,
        f"testpoint {a.testpoint!r} seen: {'vintner-testpoint: ' + a.testpoint in text}; op finished normally: {'=== OP EXIT' in text}")

    # R2: the first boot after the cut is an ordinary generation, never recovery, and it is blessed.
    sel1, cmd1 = P.report(log("b1"))
    g1 = selected_gen(sel1)
    img = P.image(b1, g1) if g1 else None
    row("R2", g1 is not None and bool(img) and img["state"] == "GOOD" and not (cmd1 and "vintner.recovery" in cmd1),
        f"selected {sel1!r}, its image {img and img['state']}")

    # R3: the recovery publish works.
    rtext = P.clean(open(log("rop"), errors="replace").read()) if os.path.isfile(log("rop")) else ""
    m = re.search(r"vintner publish: published generation (\d+)", rtext)
    n = int(m.group(1)) if m else None
    # (the exit line shares the serial console with update-initramfs's output and may be garbled)
    row("R3", n is not None, f"published generation {n}")

    # R4: and it boots, blessed, with the counter re-armed on its entry.
    sel2, cmd2 = P.report(log("b2"))
    img = P.image(b2, n) if n else None
    row("R4", n is not None and sel2 == f"vintner-os-{n}.conf" and bool(img) and img["state"] == "GOOD"
        and img.get("layout") == "profiles" and f"vintner-os-{n}+3-0.conf" in b2.get("entries", []),
        f"selected {sel2!r}, generation {n} {img and img['state']}, entries {b2.get('entries')}")

    # R5: no file on boot storage that no record owns, and the files of every image that should have some.
    images = (b2.get("manifest") or {}).get("images", [])
    gens = {i["generation"] for i in images}
    owned = {"linux": set(), "vintner": set(), "entries": set()}
    for i in images:
        g = i["generation"]
        if i.get("layout") == "profiles":
            owned["vintner"].add(f"vintner-os-{g}.efi")
            owned["entries"].add(f"vintner-os-{g}.conf")
            owned["entries"].update(f"vintner_variant-os-{g}-{v['id']}.conf" for v in i.get("variants", []))
        else:
            owned["linux"].add(f"vintner-os-{g}.efi")
            owned["linux"].update(f"vintner_variant-os-{g}-{v['id']}.efi" for v in i.get("variants", []))
    have = {"linux": {norm(x) for x in b2.get("linux", []) if gen_of(x) is not None},
            "vintner": {norm(x) for x in b2.get("vintner", [])},
            "entries": {norm(x) for x in b2.get("entries", []) if gen_of(x) is not None}}
    extra = {k: sorted(have[k] - owned[k]) for k in have if have[k] - owned[k]}
    missing = {k: sorted(owned[k] - have[k]) for k in have
               if owned[k] - have[k] and all(i["state"] in ("GOOD", "TRYING") for i in images if i["generation"] in {gen_of(x) for x in owned[k]})}
    row("R5", not extra and not missing, f"orphans {extra}, missing {missing}")

    # R6: every image that was GOOD before is still GOOD, or was collected and the publish said so.
    pre_good = [i["generation"] for i in (pre.get("manifest") or {}).get("images", []) if i["state"] == "GOOD"]
    lost = []
    for g in pre_good:
        now = P.image(b2, g)
        if now:
            if now["state"] != "GOOD":
                lost.append(f"{g}: {now['state']}")
        elif P.image(op, g) is None and op:
            pass  # the cut came after its record was removed: collected before the cut
        elif f"vintner publish: removed generation {g}" not in rtext:
            lost.append(f"{g}: gone without a message")
    row("R6", not lost, f"were GOOD {pre_good}; still fine or collected with a message: {not lost} {lost}")

    # R7: after the recovery publish the health report has no complaint about files or entries
    # (boot 1 may rightly report what the cut left, e.g. a generation whose files were collected).
    bad = [f"{b}: {h}" for b in ("b2",) for h in health(log(b)) if any(w in h for w in BAD_HEALTH)]
    row("R7", not bad, f"complaints {bad}")

    # R8: recovery never ran.
    row("R8", not any(c and "vintner.recovery" in c for c in (cmd1, cmd2)) and not any("recovery" in (s or "") for s in (sel1, sel2)),
        f"boots selected {sel1!r} and {sel2!r}")

    with open(a.results_file, "a") as f:
        for r in rows:
            f.write("\t".join(str(c) for c in r) + "\n")


def verify_gc(a):
    m = json.load(open(a.snap)).get("manifest") or {}
    imgs = {i["generation"]: i for i in m.get("images", [])}
    ok = sorted(imgs) == [2, 3, 4] and all(i["state"] == "GOOD" for i in imgs.values()) and \
        all(imgs[g].get("layout") == "profiles" for g in (2, 3, 4)) and True
    print("verify-gc", "PASS" if ok else "FAIL", {g: (i["state"], i.get("layout")) for g, i in imgs.items()})
    sys.exit(0 if ok else 1)


p = argparse.ArgumentParser()
sub = p.add_subparsers(dest="cmd", required=True)
e = sub.add_parser("evaluate")
e.add_argument("--out", required=True)
e.add_argument("--case", required=True)
e.add_argument("--testpoint", required=True)
e.add_argument("--results-file", required=True)
v = sub.add_parser("verify-gc")
v.add_argument("--snap", required=True)
a = p.parse_args()
{"evaluate": evaluate, "verify-gc": verify_gc}[a.cmd](a)
