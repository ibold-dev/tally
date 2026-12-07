#!/usr/bin/env python3
"""Static checks for the hand-written migrations.

Production is one 2 vCPU / 4 GB host with a single Postgres instance. On a box
like that the difference between a safe migration and an outage is almost always
whether it holds a lock, so this script fails the pull request on the four
patterns that do:

  * ALTER COLUMN ... TYPE       rewrites the table under ACCESS EXCLUSIVE
  * ADD COLUMN ... NOT NULL     fails outright on existing rows without DEFAULT
  * SET NOT NULL                scans under ACCESS EXCLUSIVE
  * ADD CONSTRAINT ... FOREIGN KEY without NOT VALID scans the table
  * UPDATE in a migration       holds row locks for every row it touches
  * CREATE INDEX                without CONCURRENTLY blocks writes
  * DROP / TRUNCATE             removes data a rollback cannot restore

A file that uses CONCURRENTLY must also opt out of the runner's per-file
transaction on line 1 with -- migrate:no-transaction.

Usage:
    python3 tools/check_migrations.py [dir-or-file ...]

Defaults to ./migrations. Exits 0 when nothing new is found, 1 otherwise.
"""

from __future__ import annotations

import re
import sys
from pathlib import Path

# Findings that already exist on main, keyed by (filename, rule). They are
# reported as warnings so this check can land without blocking every pull
# request on a file nobody is touching. Remove an entry when the fix ships.
KNOWN_VIOLATIONS: set[tuple[str, str]] = set()


NAME_RE = re.compile(r"^\d{4}_[a-z0-9]+(?:_[a-z0-9]+)*\.sql$")
DOLLAR_QUOTE_RE = re.compile(r"\$[A-Za-z_][A-Za-z0-9_]*\$|\$\$")

ALTER_COLUMN_TYPE_RE = re.compile(r"\bALTER\s+COLUMN\s+\S+\s+(?:SET\s+DATA\s+)?TYPE\b", re.I)
CREATE_INDEX_RE = re.compile(r"\bCREATE\s+(?:UNIQUE\s+)?INDEX\b", re.I)
CONCURRENTLY_RE = re.compile(r"\bCONCURRENTLY\b", re.I)
TRUNCATE_RE = re.compile(r"\bTRUNCATE\b", re.I)
DROP_RE = re.compile(
    r"\bDROP\s+(?:TABLE|COLUMN|INDEX|CONSTRAINT|SCHEMA|TYPE|VIEW|SEQUENCE|DATABASE|FUNCTION|TRIGGER)\b",
    re.I,
)
ADD_RE = re.compile(r"\bADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?", re.I)
NOT_NULL_RE = re.compile(r"\bNOT\s+NULL\b", re.I)
DEFAULT_RE = re.compile(r"\bDEFAULT\b", re.I)
SET_NOT_NULL_RE = re.compile(
    r"\bALTER\s+TABLE\s+\S+\s+ALTER\s+COLUMN\s+\S+\s+SET\s+NOT\s+NULL\b", re.I)
ADD_FK_RE = re.compile(r"\bADD\s+CONSTRAINT\s+\S+\s+FOREIGN\s+KEY\b", re.I)
NOT_VALID_RE = re.compile(r"\bNOT\s+VALID\b", re.I)
BACKFILL_RE = re.compile(r"^\s*UPDATE\b", re.I | re.M)



def strip_comments(sql: str) -> str:
    """Blank out -- and /* */ comments, keeping line numbers intact."""
    out: list[str] = []
    i, n = 0, len(sql)
    while i < n:
        ch = sql[i]
        if ch == "-" and sql.startswith("--", i):
            end = sql.find("\n", i)
            end = n if end == -1 else end
            out.append(" " * (end - i))
            i = end
        elif ch == "/" and sql.startswith("/*", i):
            end = sql.find("*/", i + 2)
            end = n if end == -1 else end + 2
            out.append("".join("\n" if c == "\n" else " " for c in sql[i:end]))
            i = end
        elif ch in "'\"":
            j = i + 1
            while j < n:
                if sql[j] == ch:
                    if j + 1 < n and sql[j + 1] == ch:
                        j += 2
                        continue
                    j += 1
                    break
                j += 1
            out.append(sql[i:j])
            i = j
        elif ch == "$":
            match = DOLLAR_QUOTE_RE.match(sql, i)
            if match:
                tag = match.group(0)
                end = sql.find(tag, match.end())
                end = n if end == -1 else end + len(tag)
                out.append(sql[i:end])
                i = end
            else:
                out.append(ch)
                i += 1
        else:
            out.append(ch)
            i += 1
    return "".join(out)


def split_statements(sql: str) -> list[tuple[int, str]]:
    """Split on top-level semicolons, returning (line number, statement)."""
    statements: list[tuple[int, str]] = []
    buf: list[str] = []
    depth = 0
    line = 1
    start_line: int | None = None
    i, n = 0, len(sql)

    def flush() -> None:
        nonlocal buf, start_line
        statement = "".join(buf).strip()
        if statement:
            statements.append((start_line or line, statement))
        buf = []
        start_line = None

    while i < n:
        ch = sql[i]

        if ch in "'\"":
            if start_line is None:
                start_line = line
            j = i + 1
            while j < n:
                if sql[j] == ch:
                    if j + 1 < n and sql[j + 1] == ch:
                        j += 2
                        continue
                    j += 1
                    break
                if sql[j] == "\n":
                    line += 1
                j += 1
            buf.append(sql[i:j])
            i = j
            continue

        if ch == "$":
            match = DOLLAR_QUOTE_RE.match(sql, i)
            if match:
                if start_line is None:
                    start_line = line
                tag = match.group(0)
                j = sql.find(tag, match.end())
                j = n if j == -1 else j + len(tag)
                line += sql.count("\n", i, j)
                buf.append(sql[i:j])
                i = j
                continue

        if ch == "\n":
            line += 1
        elif ch == "(":
            depth += 1
        elif ch == ")":
            depth = max(0, depth - 1)
        elif ch == ";" and depth == 0:
            flush()
            i += 1
            continue

        if not ch.isspace() and start_line is None:
            start_line = line
        buf.append(ch)
        i += 1

    flush()
    return statements


def add_column_definitions(statement: str) -> list[str]:
    """Pull out each column definition that follows ADD [COLUMN]."""
    definitions: list[str] = []
    for match in ADD_RE.finditer(statement):
        rest = statement[match.end():]
        depth = 0
        chunk: list[str] = []
        for ch in rest:
            if ch == "(":
                depth += 1
            elif ch == ")":
                if depth == 0:
                    break
                depth -= 1
            elif ch == "," and depth == 0:
                break
            chunk.append(ch)
        definitions.append("".join(chunk).strip())
    return definitions


def check_statement(statement: str) -> list[tuple[str, str]]:
    findings: list[tuple[str, str]] = []
    flat = " ".join(statement.split())

    if ALTER_COLUMN_TYPE_RE.search(flat):
        findings.append(
            ("alter-column-type", "ALTER COLUMN ... TYPE rewrites the table under ACCESS EXCLUSIVE")
        )

    if TRUNCATE_RE.search(flat):
        findings.append(("truncate", "TRUNCATE removes data that the deploy rollback cannot restore"))

    if DROP_RE.search(flat):
        findings.append(("drop", "DROP is not reversible by the deploy rollback"))

    if CREATE_INDEX_RE.search(flat) and not CONCURRENTLY_RE.search(flat):
        findings.append(
            ("create-index-not-concurrent", "CREATE INDEX without CONCURRENTLY blocks writes while it builds")
        )

    for definition in add_column_definitions(flat):
        if NOT_NULL_RE.search(definition) and not DEFAULT_RE.search(definition):
            findings.append(
                (
                    "add-column-not-null-no-default",
                    "ADD COLUMN ... NOT NULL without DEFAULT fails on existing rows",
                )
            )

    if SET_NOT_NULL_RE.search(flat):
        findings.append(
            ("set-not-null", "SET NOT NULL scans under ACCESS EXCLUSIVE; add a validated CHECK first")
        )

    if ADD_FK_RE.search(flat) and not NOT_VALID_RE.search(flat):
        findings.append(
            ("fk-without-not-valid", "FOREIGN KEY without NOT VALID scans the table and blocks writes")
        )

    if BACKFILL_RE.search(statement):
        findings.append(
            ("backfill-in-migration", "UPDATE in a migration holds locks; batch it in a job")
        )

    return findings


def collect_paths(targets: list[str]) -> list[Path]:
    paths: list[Path] = []
    for target in targets:
        path = Path(target)
        if path.is_dir():
            paths.extend(sorted(path.glob("*.sql")))
        elif path.is_file():
            paths.append(path)
        else:
            print(f"error: {target}: no such file or directory", file=sys.stderr)
            raise SystemExit(2)
    return paths


def main(argv: list[str]) -> int:
    targets = argv[1:] or ["migrations"]
    paths = collect_paths(targets)
    if not paths:
        print("error: no .sql files found", file=sys.stderr)
        return 2

    errors = 0
    warnings = 0

    for path in paths:
        if not NAME_RE.match(path.name):
            errors += 1
            print(f"{path}:1: error: filename must be NNNN_lower_snake.sql")
            continue
        raw = path.read_text(encoding="utf-8")
        sql = strip_comments(raw)

        if re.search(r"\bCONCURRENTLY\b", sql, re.I) \
                and raw.splitlines()[0].strip() != "-- migrate:no-transaction":
            errors += 1
            print(f"{path}:1: error: concurrent index must opt out with "
                  "-- migrate:no-transaction")

        for line, statement in split_statements(sql):

            for rule, message in check_statement(statement):
                if (path.name, rule) in KNOWN_VIOLATIONS:
                    warnings += 1
                    print(f"{path}:{line}: warning: {message} (known, see docs/rfc/0002-invoice-lines.md)")
                else:
                    errors += 1
                    print(f"{path}:{line}: error: {message}")

    print(f"\nchecked {len(paths)} file(s): {errors} error(s), {warnings} known warning(s)")
    return 1 if errors else 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
