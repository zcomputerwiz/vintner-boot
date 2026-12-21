#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-2.0-or-later
"""Reads boot storage of the profiles-layout lane (snap) and evaluates it (evaluate)."""
import argparse, hashlib, json, os, re, subprocess, sys, tempfile

ENV = dict(os.environ, MTOOLS_SKIP_CHECK="1")


def mtools(*args):
    return subprocess.run(args, env=ENV, capture_output=True)


def listing(disk, offset, path):
    r = mtools("mdir", "-b", "-i", f"{disk}@@{offset}", f"::{path}")
    if r.returncode != 0:
        return []  # a directory that does not exist is an empty one
    return sorted(l.strip().rsplit("/", 1)[-1] for l in r.stdout.decode().splitlines() if l.strip())


def read(disk, offset, path):
    r = mtools("mtype", "-i", f"{disk}@@{offset}", f"::{path}")
    return r.stdout if r.returncode == 0 else None


def snap(a):
    d, off = a.disk, a.offset
    out = {"linux": listing(d, off, "/EFI/Linux"), "vintner": listing(d, off, "/EFI/vintner"),
           "entries": listing(d, off, "/loader/entries"), "sha": {}}
    for directory, names in (("/EFI/vintner", out["vintner"]), ("/loader/entries", out["entries"])):
        for n in names:
            data = read(d, off, f"{directory}/{n}")
            out["sha"][f"{directory}/{n}"] = hashlib.sha256(data).hexdigest() if data is not None else None
    with tempfile.TemporaryDirectory() as t:
        for n in ("manifest-a", "manifest-b"):
            data = read(d, off, f"/vintner/state/{n}")
            if data:
                open(os.path.join(t, n), "wb").write(data)
        r = subprocess.run([a.vintner_bin, "manifest", "show", "--state-dir", t], capture_output=True, text=True)
        out["manifest"] = json.loads(r.stdout) if r.returncode == 0 else None
        out["manifest_error"] = r.stderr if r.returncode != 0 else ""
    json.dump(out, open(a.out, "w"), indent=1, sort_keys=True)


def clean(text):
    return re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", text).replace("\r", "")


def report(path):
    """(LOADER_ENTRY_SELECTED, CMDLINE) from a boot's report, or (None, None)."""
    if not os.path.isfile(path):
        return None, None
    text = clean(open(path, errors="replace").read())
    sel = re.search(r"^LOADER_ENTRY_SELECTED:[ \t]*(.*)$", text, re.M)
    cmd = re.search(r"^CMDLINE:[ \t]*(.*)$", text, re.M)
    # The loader reports the entry ID: the file name without its boot counter.
    sel = re.sub(r"\+\d+(-\d+)?(?=\.(conf|efi)$)", "", sel.group(1).strip()) if sel else None
    return sel, (cmd.group(1) if cmd else None)


def image(snapshot, gen):
    for i in (snapshot.get("manifest") or {}).get("images", []):
        if i["generation"] == gen:
            return i
    return None


def evaluate(a):
    rows = []

    def row(id_, case, ok, evidence):
        rows.append((id_, case, "PASS" if ok else "FAIL", evidence))

    def load(name):
        p = os.path.join(a.out, f"snap-{name}.json")
        return json.load(open(p)) if os.path.isfile(p) else {}

    prep, op, b1, opv, b2, b3 = (load(n) for n in ("prep", "L1-op", "L1-b1", "L1-opv", "L1-b2", "L1-b3"))

    # P1: the publisher wrote the layout, and the manifest says what it wrote.
    g2 = image(op, 2)
    uki = "/EFI/vintner/vintner-os-2.efi"
    ok = bool(g2) and g2["state"] == "TRYING" and g2.get("layout") == "profiles" and g2["uefi"]["conf_sha256"] and \
        [(v["id"], v["profile"]) for v in g2["variants"]] == [("safe", 1)] and \
        op.get("vintner") == ["vintner-os-2.efi"] and op["sha"].get(uki) == g2["uefi"]["sha256"] and \
        op.get("entries") == ["vintner-os-2+3-0.conf", "vintner_variant-os-2-safe.conf"] and \
        op["sha"].get("/loader/entries/vintner-os-2+3-0.conf") == g2["uefi"]["conf_sha256"] and \
        op["sha"].get("/loader/entries/vintner_variant-os-2-safe.conf") == g2["variants"][0]["conf_sha256"]
    row("P1", "L1", ok, f"gen2 {g2 and {k: g2.get(k) for k in ('state', 'layout')}}, /EFI/vintner {op.get('vintner')}, entries {op.get('entries')}")

    # P2: os-1 is untouched and nothing of generation 2 is in /EFI/Linux.
    ok = op.get("linux") == prep.get("linux") and bool(prep.get("linux")) and not any("vintner-os-2" in n or "variant" in n for n in op.get("linux", []))
    row("P2", "L1", ok, f"/EFI/Linux before {prep.get('linux')}, after {op.get('linux')}")

    # P3: the first boot runs generation 2's entry, and bless re-arms the entry, not a UKI.
    sel, cmd = report(os.path.join(a.out, "L1-b1.log"))
    g2 = image(b1, 2)
    ok = sel == "vintner-os-2.conf" and cmd is not None and "vintner.variant=" not in cmd and bool(g2) and g2["state"] == "GOOD" and \
        b1.get("entries") == ["vintner-os-2+3-0.conf", "vintner_variant-os-2-safe.conf"] and b1.get("linux") == prep.get("linux")
    row("P3", "L1", ok, f"selected {sel!r}, gen2 {g2 and g2['state']}, entries {b1.get('entries')}")

    # P4: a variant boot runs profile 1 and changes nothing (D-D).
    sel, cmd = report(os.path.join(a.out, "L1-b2.log"))
    g2b = image(b2, 2)
    # The boot before it (the one that set the one-shot) is the baseline: it blessed generation 2 again.
    g2o = image(opv, 2)
    ok = sel == "vintner_variant-os-2-safe.conf" and cmd is not None and "vintner.variant=safe" in cmd and \
        b2.get("entries") == opv.get("entries") and b2.get("sha") == opv.get("sha") and bool(g2b) and bool(g2o) and \
        g2b["state"] == "GOOD" and g2b["last_good"] == g2o["last_good"]
    row("P4", "L1", ok, f"selected {sel!r}, variant in cmdline {cmd is not None and 'vintner.variant=safe' in cmd}, entries {b2.get('entries')}, last_good {g2o and g2o['last_good']} -> {g2b and g2b['last_good']}")

    # P5: the one-shot is spent, so the next boot is the ordinary entry again.
    sel, cmd = report(os.path.join(a.out, "L1-b3.log"))
    ok = sel == "vintner-os-2.conf" and cmd is not None and "vintner.variant=" not in cmd and b3.get("entries") == b1.get("entries")
    row("P5", "L1", ok, f"selected {sel!r}, entries {b3.get('entries')}")

    # P9: what a product reads from vintner status: no complaint about vintner's own entries.
    bad = []
    for name in ("L1-b1", "L1-b2", "L1-b3"):
        path = os.path.join(a.out, f"{name}.log")
        m = re.search(r"^STATUS_JSON:[ \t]*(\{.*\})\s*$", clean(open(path, errors="replace").read()), re.M) if os.path.isfile(path) else None
        health = json.loads(m.group(1)).get("health", []) if m else ["no STATUS_JSON"]
        bad += [f"{name}: {h}" for h in health if "/loader/entries" in h or "untracked" in h or "unlisted" in h or "missing files" in h or h == "no STATUS_JSON"]
    row("P9", "L1", not bad, f"complaints about the entries: {bad}")

    # P6: a broken candidate of this layout is counted on its entry and falls back to os-1.
    pre, op2 = load("prep"), load("L2-op")
    counters = [load(f"L2-b{i}").get("entries") for i in (1, 2, 3)]
    want = [["vintner-os-2+2-1.conf", "vintner_variant-os-2-safe.conf"], ["vintner-os-2+1-2.conf", "vintner_variant-os-2-safe.conf"],
            ["vintner-os-2+0-3.conf", "vintner_variant-os-2-safe.conf"]]
    row("P6", "L2", counters == want, f"entries after the three tries {counters}")

    b4, b5 = load("L2-b4"), load("L2-b5")
    sel4, cmd4 = report(os.path.join(a.out, "L2-b4.log"))
    sel5, cmd5 = report(os.path.join(a.out, "L2-b5.log"))
    os1_pre, os1_b4 = image(pre, 1), image(b4, 1)
    ok = sel4 == "vintner-os-1.efi" and sel5 == "vintner-os-1.efi" and bool(os1_b4) and os1_b4["state"] == "GOOD" and \
        not any(c and "vintner.recovery" in c for c in (cmd4, cmd5))
    row("P7", "L2", ok, f"boot 4 selected {sel4!r}, boot 5 selected {sel5!r}, os-1 {os1_b4 and os1_b4['state']}, recovery in cmdline {[bool(c and 'vintner.recovery' in c) for c in (cmd4, cmd5)]}")

    g2f = image(b4, 2)
    ok = bool(g2f) and g2f["state"] == "FAILED" and b4.get("entries") == want[2] and b5.get("entries") == want[2] and \
        b4.get("sha") == b5.get("sha") and b4.get("linux") == b5.get("linux")
    row("P8", "L2", ok, f"gen2 {g2f and g2f['state']}, entries after boot 4 {b4.get('entries')}, after boot 5 {b5.get('entries')}")

    with open(a.results_file, "a") as f:
        for r in rows:
            f.write("\t".join(str(c) for c in r) + "\n")


def main():
    p = argparse.ArgumentParser()
    sub = p.add_subparsers(dest="cmd", required=True)
    s = sub.add_parser("snap")
    s.add_argument("--disk", required=True)
    s.add_argument("--offset", required=True, type=int)
    s.add_argument("--vintner-bin", required=True)
    s.add_argument("--out", required=True)
    e = sub.add_parser("evaluate")
    e.add_argument("--out", required=True)
    e.add_argument("--results-file", required=True)
    a = p.parse_args()
    {"snap": snap, "evaluate": evaluate}[a.cmd](a)


if __name__ == "__main__":
    main()
