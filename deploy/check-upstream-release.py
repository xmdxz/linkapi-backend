#!/usr/bin/env python3
"""Check an official release against custom without changing its checkout."""
import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
from urllib.request import Request, urlopen

OFFICIAL = "https://github.com/Wei-Shaw/sub2api.git"
RELEASE_API = "https://api.github.com/repos/Wei-Shaw/sub2api/releases/latest"
TAG = re.compile(r"v(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})")


def git(repo, *args, check=True):
    return subprocess.run(
        ["git", "-C", str(repo), *args], capture_output=True, check=check, timeout=180
    )


def latest_tag():
    with urlopen(Request(RELEASE_API, headers={"Accept": "application/vnd.github+json"}), timeout=20) as response:
        tag = json.loads(response.read(1024 * 1024))["tag_name"]
    if not TAG.fullmatch(tag):
        raise ValueError("invalid official release tag")
    return tag


def compare(source, custom_ref, tag, refresh_custom):
    with tempfile.TemporaryDirectory(prefix="linkapi-upstream-") as scratch:
        git(source, "clone", "--quiet", "--shared", "--no-checkout", str(source), scratch)
        if refresh_custom:
            origin = git(source, "remote", "get-url", "origin").stdout.decode().strip()
            git(scratch, "fetch", "--no-tags", origin, "refs/heads/custom")
            custom = git(scratch, "rev-parse", "FETCH_HEAD^{commit}").stdout.decode().strip()
        else:
            custom = git(source, "rev-parse", "--verify", "--end-of-options", custom_ref + "^{commit}").stdout.decode().strip()

        git(scratch, "fetch", "--no-tags", OFFICIAL, "refs/tags/" + tag)
        official = git(scratch, "rev-parse", "FETCH_HEAD^{commit}").stdout.decode().strip()
        ancestor = git(scratch, "merge-base", "--is-ancestor", official, custom, check=False)
        if ancestor.returncode == 0:
            return "included", custom
        if ancestor.returncode != 1:
            raise RuntimeError("could not compare release ancestry")

        git(scratch, "checkout", "--quiet", "--detach", custom)
        attempt = git(scratch, "-c", "user.name=LinkAPI release check", "-c", "user.email=release-check@localhost",
                      "-c", "core.hooksPath=/dev/null", "merge", "--no-commit", "--no-ff", official, check=False)
        if attempt.returncode == 0:
            return "clean", custom
        if git(scratch, "ls-files", "-u").stdout:
            return "conflict", custom
        raise RuntimeError("upstream merge check did not complete")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, default=Path.cwd())
    parser.add_argument("--custom-ref", default="HEAD")
    parser.add_argument("--refresh-custom", action="store_true", help="fetch origin/custom in the temporary clone")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        source = args.source.resolve(strict=True)
        tag = latest_tag()
        outcome, commit = compare(source, args.custom_ref, tag, args.refresh_custom)
        report = {
            "version": tag,
            "result": outcome,
            "custom_commit": commit,
            "checked_at": datetime.now(timezone.utc).isoformat(),
        }
        with tempfile.NamedTemporaryFile(mode="w", dir=args.output.parent, delete=False) as stream:
            json.dump(report, stream)
            stream.write("\n")
            temp = Path(stream.name)
        try:
            os.replace(temp, args.output)
        finally:
            temp.unlink(missing_ok=True)
    except (OSError, KeyError, ValueError, RuntimeError, subprocess.SubprocessError):
        parser.exit(1, "Official release check could not complete. The previous report was retained.\n")
    print(f"{tag}: {outcome}")


if __name__ == "__main__":
    main()
