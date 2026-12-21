#!/usr/bin/env python3
"""Scan the static OTA site layout and write index.json for the web UI.

The web front end (index.html + assets/app.js) only fetches this single file
to render the directory tree, download links and manifest summaries.
"""

import argparse
import json
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from publish import compare_versions  # noqa: E402

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DEFAULT_ROOT = os.path.join(REPO_ROOT, "docs")

SKIP_DIRS = {
    ".git",
    ".github",
    "assets",
    "docs",
    "examples",
    "node_modules",
    "scripts",
}
SKIP_FILES = {
    ".gitignore",
    ".nojekyll",
    "README.md",
    "index.html",
    "index.json",
}

MANIFEST_FIELDS = (
    "app_id",
    "version",
    "platform",
    "download_url",
    "fallback_urls",
    "size",
    "sha256",
    "change_log",
)


def iso_time(timestamp):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(timestamp))


def load_manifest(path):
    try:
        with open(path, "r", encoding="utf-8") as handle:
            data = json.load(handle)
    except (OSError, ValueError):
        return None
    if not isinstance(data, dict):
        return None
    if not data.get("app_id") or not data.get("version") or not data.get("platform"):
        return None
    return data


def scan_product(root, product):
    base = os.path.join(root, product)
    files = []
    manifests = {}
    for dirpath, dirnames, filenames in os.walk(base):
        dirnames[:] = sorted(name for name in dirnames if name not in SKIP_DIRS)
        for name in sorted(filenames):
            if name in SKIP_FILES:
                continue
            full = os.path.join(dirpath, name)
            relative = os.path.relpath(full, root).replace(os.sep, "/")
            stat = os.stat(full)
            entry = {
                "kind": "file",
                "name": name,
                "path": relative,
                "size": stat.st_size,
                "updated": iso_time(stat.st_mtime),
            }
            if name.endswith(".json"):
                data = load_manifest(full)
                if data is not None:
                    entry["kind"] = "manifest"
                    for field in MANIFEST_FIELDS:
                        if field in data:
                            entry[field] = data[field]
                    entry["file_size"] = stat.st_size
                    target = str(data.get("download_url", "")).rsplit("/", 1)[-1]
                    if target:
                        manifests[target] = data
            files.append(entry)

    for entry in files:
        if entry["kind"] != "file":
            continue
        data = manifests.get(entry["name"])
        if data is None:
            continue
        entry["kind"] = "binary"
        entry["version"] = data.get("version", "")
        entry["platform"] = data.get("platform", "")
        entry["sha256"] = data.get("sha256", "")
        entry["declared_size"] = data.get("size", 0)

    channels = {}
    for entry in files:
        parts = entry["path"].split("/")
        if len(parts) == 3 and parts[2] == "latest.json" and entry["kind"] == "manifest":
            channels[parts[1]] = {
                "name": parts[1],
                "path": entry["path"],
                "version": entry.get("version", ""),
                "platform": entry.get("platform", ""),
                "updated": entry["updated"],
                "size": entry["size"],
                "sha256": entry.get("sha256", ""),
                "change_log": entry.get("change_log", {}),
            }

    releases = {}
    for entry in files:
        parts = entry["path"].split("/")
        if len(parts) < 4 or parts[1] != "releases":
            continue
        version = parts[2]
        release = releases.setdefault(
            version,
            {
                "version": version,
                "updated": "",
                "files": [],
                "platforms": {},
            },
        )
        release["files"].append(entry)
        if entry["updated"] > release["updated"]:
            release["updated"] = entry["updated"]
        if entry["kind"] == "manifest" and parts[-1].endswith(".json"):
            platform = entry.get("platform", "")
            if platform:
                directory = os.path.dirname(entry["path"])
                binary_name = str(entry.get("download_url", "")).rsplit("/", 1)[-1]
                release["platforms"][platform] = {
                    "version": entry.get("version", version),
                    "platform": platform,
                    "manifest_path": entry["path"],
                    "binary_path": directory + "/" + binary_name if binary_name else "",
                    "size": entry.get("size", 0),
                    "sha256": entry.get("sha256", ""),
                    "change_log": entry.get("change_log", {}),
                }

    ordered = sorted(
        releases.values(),
        key=lambda item: VersionKey(item["version"]),
        reverse=True,
    )

    updated = max((entry["updated"] for entry in files), default="")
    return {
        "id": product,
        "updated": updated,
        "channels": channels,
        "releases": ordered,
        "files": sorted(files, key=lambda entry: entry["path"]),
    }


class VersionKey:
    """Sort key matching publish.compare_versions without failing hard."""

    def __init__(self, version):
        self.version = version

    def __lt__(self, other):
        try:
            return compare_versions(self.version, other.version) < 0
        except SystemExit:
            return self.version < other.version


def discover_products(root):
    products = []
    for name in sorted(os.listdir(root)):
        if name.startswith(".") or name in SKIP_DIRS:
            continue
        path = os.path.join(root, name)
        if not os.path.isdir(path):
            continue
        if os.path.isdir(os.path.join(path, "releases")):
            products.append(name)
            continue
        channels = [
            entry
            for entry in os.listdir(path)
            if os.path.isfile(os.path.join(path, entry, "latest.json"))
        ]
        if channels:
            products.append(name)
    return products


def build_index(root=None):
    root = os.path.abspath(root or DEFAULT_ROOT)
    products = [scan_product(root, name) for name in discover_products(root)]
    return {
        "generated_at": iso_time(time.time()),
        "products": products,
    }


def write_index(root=None):
    root = os.path.abspath(root or DEFAULT_ROOT)
    index = build_index(root)
    target = os.path.join(root, "index.json")
    with open(target, "w", encoding="utf-8", newline="\n") as handle:
        json.dump(index, handle, ensure_ascii=False, indent=2)
        handle.write("\n")
    return index


def main():
    parser = argparse.ArgumentParser(
        description="Rebuild index.json for the static OTA download page."
    )
    parser.add_argument(
        "--root",
        default=DEFAULT_ROOT,
        help="site root to scan (default: <repo>/docs)",
    )
    args = parser.parse_args()
    index = write_index(args.root)
    total = sum(len(product["files"]) for product in index["products"])
    print("index.json: %d products, %d files" % (len(index["products"]), total))


if __name__ == "__main__":
    main()
