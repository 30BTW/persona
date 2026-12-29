"""Prepare a local nwverse/tap update from a published macOS release (#48730)."""
import argparse
import json
from pathlib import Path
import re
import subprocess
import tempfile

from release_pr import STABLE, sha256_stream


REPOSITORY = "nwverse/persona"
DOWNLOAD = f"https://github.com/{REPOSITORY}/releases/download/"
CASK_IMAGE = "Persona-#{version}-mac-universal.dmg"
CLI = ("personad-darwin-arm64.gz", "personad-darwin-amd64.gz")


def stable_version(tag):
    match = STABLE.fullmatch(tag)
    if not match:
        raise ValueError(f"expected a stable vX.Y.Z tag, got {tag!r}")
    return tuple(map(int, match.groups()))


def assets_for(tag):
    return (*CLI, CASK_IMAGE.replace("#{version}", tag[1:]))


def verified_hashes(tag, release, downloads):
    stable_version(tag)
    if (not isinstance(release, dict) or release.get("tagName") != tag or release.get("isDraft") is not False
            or release.get("isPrerelease") is not False):
        raise ValueError(f"{tag} must be a published stable release")

    entries = release.get("assets")
    if not isinstance(entries, list) or not all(isinstance(item, dict) for item in entries):
        raise ValueError("invalid release asset list")
    hashes = {}
    for name in assets_for(tag):
        assets = [item for item in entries if item.get("name") == name]
        if len(assets) != 1 or assets[0].get("url") != DOWNLOAD + tag + "/" + name:
            raise ValueError(f"expected one official {tag} asset named {name}")
        path = downloads / name
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"missing release file: {name}")
        with path.open("rb") as stream:
            digest = sha256_stream(stream)
        if assets[0].get("digest") != "sha256:" + digest:
            raise ValueError(f"SHA-256 mismatch for {name}")
        hashes[name] = digest
    return hashes


def replace_pin(text, pattern, tag, digest):
    matches = list(re.finditer(pattern, text, re.MULTILINE))
    if len(matches) != 1:
        raise ValueError("unexpected Homebrew recipe layout")
    match = matches[0]
    old_tag = "v" + match["version"]
    if stable_version(old_tag) > stable_version(tag):
        raise ValueError(f"refusing to downgrade {old_tag} to {tag}")
    if old_tag == tag and match["sha"] != digest:
        raise ValueError(f"published checksum changed for {tag}")
    return (text[:match.start("version")] + tag[1:] + text[match.end("version"):match.start("sha")]
            + digest + text[match.end("sha"):])


def prepare(tap, tag, release, downloads):
    hashes = verified_hashes(tag, release, downloads)
    cask = tap / "Casks/persona.rb"
    formula = tap / "Formula/personad.rb"
    for path in (cask, formula):
        if path.is_symlink() or path.resolve().parent.parent != tap.resolve():
            raise ValueError(f"expected a recipe inside the tap: {path}")
    desktop = cask.read_text(encoding="utf-8")
    cli = formula.read_text(encoding="utf-8")

    # Keep each CLI digest attached to its own archive, independent of block order.
    version = r'(?P<version>[0-9.]+)'
    checksum = r'"\n +sha256 "(?P<sha>[0-9a-f]{64})"$'
    image = assets_for(tag)[-1]
    expected_url = f'  url "{DOWNLOAD}v#{{version}}/{CASK_IMAGE}"'
    if re.findall(r'^ +url .*$', desktop, re.MULTILINE) != [expected_url]:
        raise ValueError("unexpected Persona desktop URL")
    new_desktop = replace_pin(desktop, r'^  version "' + version + checksum, tag, hashes[image])
    if len(re.findall(r"^ +url ", cli, re.MULTILINE)) != len(CLI):
        raise ValueError("unexpected personad URLs")
    new_cli = cli
    for name in CLI:
        pattern = r'^ +url "' + re.escape(DOWNLOAD) + "v" + version + "/" + re.escape(name) + checksum
        new_cli = replace_pin(new_cli, pattern, tag, hashes[name])

    # Finish all release and recipe checks before touching either file.
    for path, old, new in ((cask, desktop, new_desktop), (formula, cli, new_cli)):
        if old != new:
            path.write_text(new, encoding="utf-8")
            print(f"Updated {path} to {tag}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("tag", help="Published stable release, e.g. v0.28.0")
    parser.add_argument("tap", type=Path, help="Local checkout of nwverse/tap")
    parser.add_argument("--downloads", type=Path, help="Reuse previously downloaded release assets")
    args = parser.parse_args()
    try:
        stable_version(args.tag)
        target = [args.tag, "--repo", REPOSITORY]
        release = json.loads(subprocess.check_output(
            ["gh", "release", "view", *target, "--json", "tagName,isDraft,isPrerelease,assets"], timeout=60))
        with tempfile.TemporaryDirectory() as tmp:
            if args.downloads is None:
                patterns = [arg for name in assets_for(args.tag) for arg in ("--pattern", name)]
                subprocess.run(["gh", "release", "download", *target, "--dir", tmp, *patterns],
                               timeout=600, check=True)
            prepare(args.tap, args.tag, release, args.downloads or Path(tmp))
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        parser.error(str(exc))


if __name__ == "__main__":
    main()
