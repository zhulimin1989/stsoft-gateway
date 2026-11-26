#!/usr/bin/env python3
"""Clone or update model router projects into a target directory."""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from pathlib import Path


DEFAULT_TARGET = Path("/mnt/d/github/modelrouter")
DEFAULT_METADATA = Path(__file__).with_name("modelrouter_projects.json")
DEFAULT_GITHUB_MIRRORS = [
    "https://gitclone.com/github.com/",
]


def load_projects(path: Path) -> list[dict]:
    data = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(data, list):
        raise ValueError(f"metadata must be a list: {path}")
    return data


def run(cmd: list[str], cwd: Path | None = None) -> None:
    print("+", " ".join(cmd))
    subprocess.run(cmd, cwd=str(cwd) if cwd else None, check=True)


def candidate_repo_urls(project: dict) -> list[str]:
    explicit = [
        url for url in project.get("mirror_repo_urls", []) if isinstance(url, str) and url
    ]
    repo_url = project["repo_url"]
    if explicit:
        return explicit + [repo_url]

    prefix = "https://github.com/"
    if not repo_url.startswith(prefix):
        return [repo_url]

    suffix = repo_url[len(prefix) :]
    urls = [mirror + suffix for mirror in DEFAULT_GITHUB_MIRRORS]
    urls.append(repo_url)
    return urls


def run_with_fallbacks(cmd_factory, project: dict) -> None:
    errors = []
    for candidate in candidate_repo_urls(project):
        try:
            run(cmd_factory(candidate))
            return
        except subprocess.CalledProcessError as exc:
            errors.append((candidate, exc.returncode))
            print(f"! failed via {candidate} (exit={exc.returncode})")

    message = ", ".join(f"{url} -> {code}" for url, code in errors)
    raise RuntimeError(f"all repo urls failed: {message}")


def clone_or_update(project: dict, target_root: Path) -> None:
    slug = project["slug"]
    repo_url = project.get("repo_url")
    if not repo_url:
        print(f"- skip {slug}: no repo_url")
        return

    repo_dir = target_root / slug
    if repo_dir.exists():
        print(f"- update {slug} -> {repo_dir}")
        def update_cmd(candidate: str) -> list[str]:
            run(["git", "-C", str(repo_dir), "remote", "set-url", "origin", candidate])
            return ["git", "-C", str(repo_dir), "pull", "--ff-only"]

        run_with_fallbacks(update_cmd, project)
        return

    print(f"- clone {slug} -> {repo_dir}")
    run_with_fallbacks(
        lambda candidate: [
            "git",
            "clone",
            "--depth",
            "1",
            "--single-branch",
            "--no-tags",
            "--filter=blob:none",
            candidate,
            str(repo_dir),
        ],
        project,
    )


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Clone/update open-source model routing projects."
    )
    parser.add_argument(
        "--metadata",
        type=Path,
        default=DEFAULT_METADATA,
        help=f"project metadata json (default: {DEFAULT_METADATA})",
    )
    parser.add_argument(
        "--target",
        type=Path,
        default=DEFAULT_TARGET,
        help=f"target directory (default: {DEFAULT_TARGET})",
    )
    parser.add_argument(
        "--all",
        action="store_true",
        help="include commercial entries in the listing output",
    )
    parser.add_argument(
        "--project",
        action="append",
        default=[],
        help="limit to one or more project slugs",
    )
    parser.add_argument(
        "--list",
        action="store_true",
        help="list projects without cloning",
    )
    args = parser.parse_args()

    projects = load_projects(args.metadata)
    selected = []
    wanted = set(args.project)

    for project in projects:
        if wanted and project["slug"] not in wanted:
            continue
        if not args.all and project["kind"] != "open_source":
            continue
        selected.append(project)

    if not selected:
        print("no projects selected", file=sys.stderr)
        return 1

    if args.list:
        for project in selected:
            print(
                f"{project['slug']}\t{project['kind']}\t"
                f"{project.get('repo_url', '') or project.get('docs_url', '')}"
            )
        return 0

    args.target.mkdir(parents=True, exist_ok=True)
    for project in selected:
        clone_or_update(project, args.target)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
