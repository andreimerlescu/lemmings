#!/usr/bin/env python3
"""Render a Homebrew Ruby formula for Lemmings (zero third-party dependencies).

Reads the semantic version from VERSION (unless --version is provided) and
optionally parses a SHA256SUMS manifest (--checksums) to embed verified
SHA-256 digests for release tarballs, platform binaries, or source archives.
"""

import argparse
import os
import re
import sys

DEFAULT_REPO = "andreimerlescu/lemmings"
DEFAULT_OUTPUT = "packaging/homebrew/lemmings.rb"
DEFAULT_VERSION_FILE = "VERSION"
GO_MODULE = "github.com/andreimerlescu/lemmings/v2"
FORMULA_DESC = "Stateful multi-protocol load testing and host capacity benchmarking tool"
FORMULA_LICENSE = "Apache-2.0"

REPO_RE = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
VERSION_RE = re.compile(r"^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.-]+)?$")
SHA256_LINE_RE = re.compile(r"^\s*([0-9a-fA-F]{64})\s+\*?(.+?)\s*$")
FILENAME_RE = re.compile(r"^[A-Za-z0-9._-]+$")


def read_default_version(version_file: str = DEFAULT_VERSION_FILE) -> str:
    try:
        with open(version_file, "r", encoding="utf-8") as fh:
            raw = fh.read().strip()
    except OSError as exc:
        raise ValueError(f"unable to read {version_file}: {exc}") from exc
    return normalize_version(raw)


def normalize_version(raw: str) -> str:
    ver = raw.strip()
    if ver.startswith("v"):
        ver = ver[1:]
    if not VERSION_RE.fullmatch(ver):
        raise ValueError(f"invalid semantic version: {raw!r}")
    return ver


def validate_repo(repo: str) -> str:
    cleaned = repo.strip().strip("/")
    if not REPO_RE.fullmatch(cleaned):
        raise ValueError(f"invalid GitHub repo slug (expected owner/name): {repo!r}")
    return cleaned


def validate_filename(raw: str) -> str:
    """Validate a release asset filename against a strict allowlist (S9).

    Rejects Ruby interpolation syntax (#{...}), quotes, whitespace, slashes,
    parent-directory traversal (..), and control characters.
    """
    filename = raw.strip()
    if (
        not filename
        or filename in (".", "..")
        or ".." in filename
        or not FILENAME_RE.fullmatch(filename)
    ):
        raise ValueError(f"unsafe filename {raw!r}")
    return filename


def parse_checksums(path: str) -> dict[str, str]:
    """Parse a sha256sum / shasum -a 256 manifest into {filename: hex_sha256}."""
    entries: dict[str, str] = {}
    with open(path, "r", encoding="utf-8") as fh:
        for lineno, line in enumerate(fh, start=1):
            stripped = line.strip()
            if not stripped or stripped.startswith("#"):
                continue
            match = SHA256_LINE_RE.match(stripped)
            if not match:
                raise ValueError(f"{path}:{lineno}: unrecognized SHA-256 entry")
            digest = match.group(1).lower()
            try:
                filename = validate_filename(match.group(2))
            except ValueError as exc:
                raise ValueError(f"{path}:{lineno}: {exc}") from exc
            entries[filename] = digest
    return entries


def classify_checksums(entries: dict[str, str], version: str) -> tuple[str | None, dict[tuple[str, str], tuple[str, str, bool]]]:
    """Match source tarball and/or platform release artifacts from SHA256SUMS.

    Returns (source_sha, platform_map) where platform_map maps
    (os_name, arch_name) -> (filename, sha256, is_archive).
    """
    source_candidates = {
        f"v{version}.tar.gz",
        f"lemmings-{version}.tar.gz",
        f"lemmings-v{version}.tar.gz",
        f"lemmings-{version}-src.tar.gz",
    }
    source_sha: str | None = None
    for name in source_candidates:
        if name in entries:
            source_sha = entries[name]
            break

    platforms: dict[tuple[str, str], tuple[str, str, bool]] = {}
    arch_aliases = {
        "arm64": ("arm64", "aarch64"),
        "amd64": ("amd64", "x86_64"),
    }
    archive_exts = (".tar.gz", ".tgz", ".zip")

    for filename, digest in sorted(entries.items()):
        lower = filename.lower()
        if "windows" in lower or lower.endswith(".exe") or lower.endswith(".json"):
            continue
        if filename in source_candidates:
            continue

        os_match = None
        if "darwin" in lower or "macos" in lower:
            os_match = "darwin"
        elif "linux" in lower:
            os_match = "linux"
        if not os_match:
            continue

        arch_match = None
        for canonical_arch, aliases in arch_aliases.items():
            if any(alias in lower for alias in aliases):
                arch_match = canonical_arch
                break
        if not arch_match:
            continue

        is_archive = lower.endswith(archive_exts)
        key = (os_match, arch_match)
        existing = platforms.get(key)
        # Prefer packaged archives (.tar.gz/.tgz/.zip) over raw binaries.
        if existing is None or (is_archive and not existing[2]):
            platforms[key] = (filename, digest, is_archive)

    return source_sha, platforms


def render_source_formula(repo: str, version: str, source_sha: str | None) -> str:
    homepage = f"https://github.com/{repo}"
    archive_url = f"{homepage}/archive/refs/tags/v{version}.tar.gz"
    head_url = f"{homepage}.git"

    lines = [
        "# typed: false",
        "# frozen_string_literal: true",
        "",
        "# Generated by scripts/render-homebrew-formula.py — do not edit manually.",
        "# Local build-from-source install:",
        "#   brew install --build-from-source ./packaging/homebrew/lemmings.rb",
        "class Lemmings < Formula",
        f'  desc "{FORMULA_DESC}"',
        f'  homepage "{homepage}"',
        f'  url "{archive_url}"',
    ]
    if source_sha:
        lines.append(f'  sha256 "{source_sha}"')
    else:
        lines.append("  # sha256 omitted: pass --checksums bin/SHA256SUMS when publishing a tagged release.")
    lines.extend([
        f'  version "{version}"',
        f'  license "{FORMULA_LICENSE}"',
        f'  head "{head_url}", branch: "main"',
        "",
        '  depends_on "go" => :build',
        "",
        "  def install",
        f'    ldflags = "-s -w -X {GO_MODULE}/internal/version.Build=v#{{version}}"',
        '    system "go", "build", "-trimpath", "-ldflags", ldflags, "-o", bin/"lemmings", "./cmd/lemmings"',
        "  end",
        "",
        "  test do",
        '    assert_match version.to_s, shell_output("#{bin}/lemmings -version")',
        "  end",
        "end",
        "",
    ])
    return "\n".join(lines)


def render_binary_formula(
    repo: str,
    version: str,
    platforms: dict[tuple[str, str], tuple[str, str, bool]],
) -> str:
    homepage = f"https://github.com/{repo}"
    release_base = f"{homepage}/releases/download/v{version}"
    head_url = f"{homepage}.git"

    lines = [
        "# typed: false",
        "# frozen_string_literal: true",
        "",
        "# Generated by scripts/render-homebrew-formula.py — do not edit manually.",
        "class Lemmings < Formula",
        f'  desc "{FORMULA_DESC}"',
        f'  homepage "{homepage}"',
        f'  version "{version}"',
        f'  license "{FORMULA_LICENSE}"',
        "",
        "  head do",
        f'    url "{head_url}", branch: "main"',
        '    depends_on "go" => :build',
        "  end",
        "",
    ]

    os_blocks = [
        ("darwin", "on_macos"),
        ("linux", "on_linux"),
    ]
    arch_blocks = [
        ("arm64", "on_arm"),
        ("amd64", "on_intel"),
    ]

    for os_key, os_dsl in os_blocks:
        has_any = any((os_key, arch_key) in platforms for arch_key, _ in arch_blocks)
        if not has_any:
            continue
        lines.append(f"  {os_dsl} do")
        for arch_key, arch_dsl in arch_blocks:
            entry = platforms.get((os_key, arch_key))
            if not entry:
                continue
            filename, digest, is_archive = entry
            filename = validate_filename(filename)
            lines.append(f"    {arch_dsl} do")
            if is_archive:
                lines.append(f'      url "{release_base}/{filename}"')
            else:
                lines.append(f'      url "{release_base}/{filename}", using: :nounzip')
            lines.append(f'      sha256 "{digest}"')
            lines.append("    end")
        lines.append("  end")
        lines.append("")

    # Build install block handling both --HEAD source builds and pre-built assets.
    lines.extend([
        "  def install",
        "    if build.head?",
        f'      ldflags = "-s -w -X {GO_MODULE}/internal/version.Build=v#{{version}}"',
        '      system "go", "build", "-trimpath", "-ldflags", ldflags, "-o", bin/"lemmings", "./cmd/lemmings"',
        "    else",
    ])

    all_archives = all(entry[2] for entry in platforms.values())
    if all_archives:
        lines.append('      bin.install "lemmings"')
    else:
        lines.append('      if File.exist?("lemmings")')
        lines.append('        bin.install "lemmings"')
        lines.append("      else")
        lines.append('        binary = Dir["lemmings-*"].find { |f| File.file?(f) }')
        lines.append('        odie "lemmings binary not found in release asset" unless binary')
        lines.append('        bin.install binary => "lemmings"')
        lines.append("      end")

    lines.extend([
        "    end",
        "  end",
        "",
        "  test do",
        '    assert_match version.to_s, shell_output("#{bin}/lemmings -version")',
        "  end",
        "end",
        "",
    ])
    return "\n".join(lines)


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Render packaging/homebrew/lemmings.rb Homebrew formula for Lemmings."
    )
    parser.add_argument(
        "--version",
        default="",
        help="Semantic version (with or without leading v); defaults to VERSION file.",
    )
    parser.add_argument(
        "--checksums",
        default="",
        help="Optional path to bin/SHA256SUMS manifest to embed SHA-256 digests.",
    )
    parser.add_argument(
        "--repo",
        default=DEFAULT_REPO,
        help=f"GitHub repository slug owner/name (default: {DEFAULT_REPO}).",
    )
    parser.add_argument(
        "-o",
        "--output",
        default=DEFAULT_OUTPUT,
        help=f"Output Ruby formula path (default: {DEFAULT_OUTPUT}).",
    )
    args = parser.parse_args()

    try:
        repo = validate_repo(args.repo)
        version = normalize_version(args.version) if args.version else read_default_version()
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    source_sha: str | None = None
    platforms: dict[tuple[str, str], tuple[str, str, bool]] = {}
    if args.checksums:
        try:
            checksum_entries = parse_checksums(args.checksums)
        except (OSError, ValueError) as exc:
            print(f"error: failed to read checksums from {args.checksums}: {exc}", file=sys.stderr)
            return 1
        source_sha, platforms = classify_checksums(checksum_entries, version)

    if platforms:
        formula = render_binary_formula(repo, version, platforms)
        mode_note = f"pre-built release assets ({len(platforms)} platform target(s) verified from {args.checksums})"
    else:
        formula = render_source_formula(repo, version, source_sha)
        if source_sha:
            mode_note = f"source archive with verified SHA-256 from {args.checksums}"
        else:
            mode_note = (
                "source-build formula without sha256 (usable immediately with "
                f"`brew install --build-from-source ./{args.output}`; pass --checksums bin/SHA256SUMS for release taps)"
            )

    out_dir = os.path.dirname(args.output)
    if out_dir:
        os.makedirs(out_dir, exist_ok=True)
    with open(args.output, "w", encoding="utf-8") as fh:
        fh.write(formula)

    print(f"Wrote Homebrew formula for {repo} v{version} to {args.output} ({mode_note})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
