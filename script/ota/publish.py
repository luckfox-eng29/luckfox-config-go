#!/usr/bin/env python3
"""Publish release binaries and manifests for the static OTA site.

The site root defaults to <repo>/docs, which is what GitHub Pages serves.
Layout produced under that root:

    <product>/releases/<version>/<binary>
    <product>/releases/<version>/<short-platform>.json
    <product>/<short-platform>/latest.json
    index.json (rebuilt by build_index.py)

Every manifest matches the contract enforced by luckfox-config (internal/ota):
app_id, version, platform, download_url, size, sha256, change_log. The
download_url is relative to the product directory, so the client resolves it
against the site that served the manifest.
"""

import argparse
import hashlib
import json
import os
import re
import shutil
import struct
import subprocess
import sys

MAX_BINARY_SIZE = 128 << 20
MAX_MANIFEST_SIZE = 64 << 10

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DEFAULT_ROOT = os.path.join(REPO_ROOT, "docs")

VERSION_RE = re.compile(
    r"^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?"
    r"(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$"
)
APP_ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]*$")

ELF_MACHINE = {"linux-armv7": (1, 40), "linux-arm64": (2, 183)}
GO_ARCH = {"linux-armv7": "arm", "linux-arm64": "arm64"}

DEFAULT_BINARIES = {
    "luckfox-config": (
        ("linux-armv7", "dist/luckfox-config-arm"),
        ("linux-arm64", "dist/luckfox-config-arm64"),
    ),
}


def fail(message):
    sys.stderr.write("error: %s\n" % message)
    raise SystemExit(1)


def short_platform(platform):
    if platform.startswith("linux-"):
        return platform[len("linux-") :]
    return platform


def parse_version(value):
    if len(value) > 256 or not VERSION_RE.match(value):
        fail("invalid release version %r; expected vMAJOR.MINOR.PATCH" % value)
    base, _, _ = value[1:].partition("+")
    core, _, pre = base.partition("-")
    core_parts = core.split(".")
    for part in core_parts:
        if len(part) > 1 and part[0] == "0":
            fail("leading zero in release version %r" % value)
    pre_parts = pre.split(".") if pre else []
    for part in pre_parts:
        if part.isdigit() and len(part) > 1 and part[0] == "0":
            fail("leading zero in prerelease %r" % value)
    return core_parts, pre_parts


def compare_versions(left, right):
    lc, lp = parse_version(left)
    rc, rp = parse_version(right)
    for a, b in zip(lc, rc):
        a, b = a.lstrip("0") or "0", b.lstrip("0") or "0"
        if len(a) != len(b):
            return -1 if len(a) < len(b) else 1
        if a != b:
            return -1 if a < b else 1
    if not lp and not rp:
        return 0
    if not lp:
        return 1
    if not rp:
        return -1
    for a, b in zip(lp, rp):
        an, bn = a.isdigit(), b.isdigit()
        if an and bn:
            a0, b0 = a.lstrip("0") or "0", b.lstrip("0") or "0"
            if len(a0) != len(b0):
                return -1 if len(a0) < len(b0) else 1
            if a0 != b0:
                return -1 if a0 < b0 else 1
        elif an != bn:
            return -1 if an else 1
        elif a != b:
            return -1 if a < b else 1
    if len(lp) == len(rp):
        return 0
    return -1 if len(lp) < len(rp) else 1


def check_elf(path, platform):
    """Validate the ELF header fields enforced by luckfox-config InspectBinary."""
    expected = ELF_MACHINE.get(platform)
    with open(path, "rb") as handle:
        header = handle.read(64)
        if len(header) < 52 or header[:4] != b"\x7fELF":
            fail("%s is not an ELF binary" % path)
        elf_class = header[4]
        elf_data = header[5]
        if elf_data != 1:
            fail("%s is not a little-endian ELF binary" % path)
        if elf_class == 2:
            elf_type = struct.unpack_from("<H", header, 16)[0]
            machine = struct.unpack_from("<H", header, 18)[0]
            phoff = struct.unpack_from("<Q", header, 32)[0]
            phentsize = struct.unpack_from("<H", header, 54)[0]
            phnum = struct.unpack_from("<H", header, 56)[0]
        else:
            elf_type = struct.unpack_from("<H", header, 16)[0]
            machine = struct.unpack_from("<H", header, 18)[0]
            phoff = struct.unpack_from("<I", header, 28)[0]
            phentsize = struct.unpack_from("<H", header, 42)[0]
            phnum = struct.unpack_from("<H", header, 44)[0]
        if expected is not None and (elf_class, machine) != expected:
            fail("%s ELF class/machine does not match %s" % (path, platform))
        if elf_type != 2:
            fail("%s must be a statically linked executable (ET_EXEC)" % path)
        handle.seek(phoff)
        table = handle.read(phentsize * phnum)
        for index in range(phnum):
            start = index * phentsize
            if start + 4 > len(table):
                break
            p_type = struct.unpack_from("<I", table, start)[0]
            if p_type == 3:
                fail("%s contains PT_INTERP; expected a static binary" % path)


def check_go_buildinfo(path, platform, version):
    """Cross-check Go build settings when the local go tool is available."""
    go = shutil.which("go")
    if not go:
        return "skipped (go tool not found)"
    result = subprocess.run(
        [go, "version", "-m", path], capture_output=True, text=True, check=False
    )
    if result.returncode != 0:
        return "skipped (no Go build info)"
    text = result.stdout
    found = {}
    for line in text.splitlines():
        for field in line.split("\t"):
            key, sep, value = field.strip().partition("=")
            if sep and key and " " not in key:
                found[key] = value
    if not found:
        return "skipped (no Go build info)"
    goarch = GO_ARCH.get(platform)
    if goarch and found.get("GOARCH") not in (None, goarch):
        fail("%s GOARCH=%s does not match %s" % (path, found.get("GOARCH"), goarch))
    if found.get("CGO_ENABLED") not in (None, "0"):
        fail("%s must be built with CGO_ENABLED=0" % path)
    if platform == "linux-armv7" and found.get("GOARM") not in (None, "7"):
        fail("%s must be built with GOARM=7" % path)
    if platform == "linux-arm64" and found.get("GOARM64") not in (None, "v8.0"):
        fail("%s must be built with GOARM64=v8.0" % path)
    if "luckfox-config/internal/version.Version=" + version not in text:
        fail("%s does not embed version %s" % (path, version))
    return "ok"


def hash_file(path):
    digest = hashlib.sha256()
    size = 0
    with open(path, "rb") as handle:
        while True:
            chunk = handle.read(1 << 20)
            if not chunk:
                break
            digest.update(chunk)
            size += len(chunk)
    return digest.hexdigest(), size


def write_json(path, payload):
    data = json.dumps(payload, ensure_ascii=False, indent=2, sort_keys=False) + "\n"
    if len(data.encode("utf-8")) > MAX_MANIFEST_SIZE:
        fail("manifest for %s exceeds %d bytes" % (path, MAX_MANIFEST_SIZE))
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="\n") as handle:
        handle.write(data)


def load_existing_version(path):
    if not os.path.exists(path):
        return None
    try:
        with open(path, "r", encoding="utf-8") as handle:
            return json.load(handle).get("version")
    except (ValueError, OSError):
        return None


def parse_binary_spec(spec):
    platform, sep, path = spec.partition("=")
    if not sep or not platform or not path:
        fail("invalid --binary %r; expected <platform>=<path>" % spec)
    return platform, path


def build_all(version):
    cmd = ["make", "build-all", "VERSION=" + version]
    print("building: %s" % " ".join(cmd), flush=True)
    result = subprocess.run(cmd, cwd=REPO_ROOT, check=False)
    if result.returncode != 0:
        fail("build failed: %s" % " ".join(cmd))


def main():
    parser = argparse.ArgumentParser(
        description="Publish a release into the static OTA site layout."
    )
    parser.add_argument(
        "--root", default=DEFAULT_ROOT, help="site root (default: <repo>/docs)"
    )
    parser.add_argument("--product", required=True, help="application id, e.g. luckfox-config")
    parser.add_argument("--version", required=True, help="release version, e.g. v0.0.4")
    parser.add_argument(
        "--binary",
        action="append",
        default=[],
        metavar="PLATFORM=PATH",
        help="release binary per platform; repeat for each platform",
    )
    parser.add_argument(
        "--skip-build",
        action="store_true",
        help="skip make build-all before publishing",
    )
    parser.add_argument("--en", default="", help="English change log text (optional)")
    parser.add_argument("--force", action="store_true", help="overwrite an existing release or downgrade")
    parser.add_argument("--skip-elf-check", action="store_true", help="skip ELF validation (non-Linux products)")
    parser.add_argument("--dry-run", action="store_true", help="print planned files without writing")
    parser.add_argument("--no-index", action="store_true", help="skip rebuilding index.json")
    args = parser.parse_args()

    if not APP_ID_RE.match(args.product):
        fail("invalid product id %r" % args.product)
    parse_version(args.version)
    if not args.binary:
        defaults = DEFAULT_BINARIES.get(args.product)
        if not defaults:
            fail("at least one --binary is required for product %r" % args.product)
        args.binary = [
            "%s=%s" % (platform, os.path.join(REPO_ROOT, path))
            for platform, path in defaults
        ]
    if args.product in DEFAULT_BINARIES and not args.skip_build:
        build_all(args.version)

    root = os.path.abspath(args.root)
    release_dir = os.path.join(root, args.product, "releases", args.version)

    entries = []
    seen_platforms = set()
    seen_names = set()
    for spec in args.binary:
        platform, path = parse_binary_spec(spec)
        if platform in seen_platforms:
            fail("duplicate platform %r" % platform)
        seen_platforms.add(platform)
        if not os.path.isfile(path):
            fail("binary not found: %s" % path)
        name = os.path.basename(path)
        if name in seen_names:
            fail("duplicate binary file name %r" % name)
        seen_names.add(name)
        if not args.skip_elf_check and platform in ELF_MACHINE:
            check_elf(path, platform)
        digest, size = hash_file(path)
        if size <= 0 or size > MAX_BINARY_SIZE:
            fail("%s size %d exceeds the %d byte limit" % (path, size, MAX_BINARY_SIZE))
        buildinfo = "skipped"
        if not args.skip_elf_check and platform in GO_ARCH:
            buildinfo = check_go_buildinfo(path, platform, args.version)
        entries.append(
            {
                "platform": platform,
                "path": path,
                "name": name,
                "sha256": digest,
                "size": size,
                "buildinfo": buildinfo,
            }
        )

    if os.path.isdir(release_dir) and os.listdir(release_dir) and not args.force:
        fail("release directory already exists: %s (use --force to overwrite)" % release_dir)

    change_log = {}
    if args.en:
        change_log["en"] = args.en

    planned = []
    for entry in entries:
        short = short_platform(entry["platform"])
        relative = "/".join(["releases", args.version, entry["name"]])
        manifest = {
            "app_id": args.product,
            "version": args.version,
            "platform": entry["platform"],
            "download_url": relative,
            "size": entry["size"],
            "sha256": entry["sha256"],
        }
        if change_log:
            manifest["change_log"] = change_log

        latest_path = os.path.join(root, args.product, short, "latest.json")
        existing = load_existing_version(latest_path)
        if existing and not args.force:
            order = compare_versions(args.version, existing)
            if order <= 0:
                fail(
                    "version %s must be greater than published %s version %s (use --force to override)"
                    % (args.version, short, existing)
                )

        planned.append(
            {
                "manifest": manifest,
                "archive_path": os.path.join(release_dir, short + ".json"),
                "latest_path": latest_path,
                "binary_path": os.path.join(release_dir, entry["name"]),
                "source": entry["path"],
                "buildinfo": entry["buildinfo"],
            }
        )

    for item in planned:
        print("binary    %s" % item["binary_path"])
        print("manifest  %s" % item["archive_path"])
        print("channel   %s" % item["latest_path"])
    if args.dry_run:
        return

    os.makedirs(release_dir, exist_ok=True)
    for item in planned:
        shutil.copyfile(item["source"], item["binary_path"])
        write_json(item["archive_path"], item["manifest"])
        write_json(item["latest_path"], item["manifest"])
        print("%s: build info %s" % (item["manifest"]["platform"], item["buildinfo"]))

    print("published %s %s" % (args.product, args.version))
    if not args.no_index:
        import build_index

        index = build_index.write_index(root)
        print(
            "index.json: %d products, %d files"
            % (
                len(index["products"]),
                sum(len(product["files"]) for product in index["products"]),
            )
        )


if __name__ == "__main__":
    main()
