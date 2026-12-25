#!/usr/bin/env python3
"""Write THIRD_PARTY_NOTICES.txt: the licenses of everything linked into the plugin.

    notices.py          write the file
    notices.py --check  fail when it is out of date
"""
import json
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
TARGET = ROOT / "THIRD_PARTY_NOTICES.txt"
FORMAT = "{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}"
NAMES = ("LICENSE", "LICENCE", "COPYING", "NOTICE", "COPYRIGHT")


def go(*args, **env):
    return subprocess.check_output(["go", *args], cwd=ROOT, env={**os.environ, **env}, text=True)


def modules(platforms):
    found = set()
    for platform in platforms:
        found.update(go("list", "-deps", "-f", FORMAT, ".", CGO_ENABLED="0",
                        GOOS=platform["os"], GOARCH=platform["arch"]).split("\n"))
    return sorted(tuple(line.split("|", 2)) for line in found if line)


def license_files(directory):
    return sorted(p for p in Path(directory).iterdir() if p.is_file() and p.name.upper().startswith(NAMES))


def notices():
    platforms = json.loads((ROOT / "manifest.json").read_text(encoding="utf-8"))["supported_platforms"]
    # A copy, because some Linux packages of Go leave the file out.
    go_license = (ROOT / "scripts" / "GO_LICENSE.txt").read_text(encoding="utf-8").strip()
    parts = ["Upgrade Guard includes the following third-party software.\n"
             "The source code of each module is available at https://pkg.go.dev/<module>@<version>.\n",
             f"=== Go standard library ===\n\n{go_license}\n"]
    for name, version, directory in modules(platforms):
        files = license_files(directory)
        if not files:
            raise SystemExit(f"{name} has no license file")
        texts = [p.read_text(encoding="utf-8", errors="replace").strip() for p in files]
        parts.append(f"=== {name} {version} ===\n\n" + "\n\n".join(texts) + "\n")
    return "\n".join(parts)


if __name__ == "__main__":
    text = notices()
    if sys.argv[1:] == ["--check"]:
        if not TARGET.is_file() or TARGET.read_text(encoding="utf-8") != text:
            raise SystemExit("THIRD_PARTY_NOTICES.txt is out of date; run make notices")
    else:
        TARGET.write_text(text, encoding="utf-8")
