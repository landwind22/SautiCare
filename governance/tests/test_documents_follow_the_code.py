"""The reference pages name what the repository holds.

A reader of the documents finds each page from docs/README.md, each program in
the layout, each configuration file and environment variable in its reference,
and each decision and migration in the record of design changes. The Go tests
do the same for what only the code knows: the privileges in stores.md
(internal/platform/pg), the entry types in events.md (internal/audit) and the
roles in api.md (internal/platform/consoleapi).
"""
import re
import subprocess
import unittest
from pathlib import Path

from governance.tests.helpers import ROOT

# The record of design changes begins here. What is older is in the ADRs only.
FIRST_ADR = 60
LAST_MIGRATION_BEFORE = {"analytic": 2, "audit": 3, "linkage": 2, "media": 2, "operational": 48}
READS_ENV = re.compile(r'(?:(?:Getenv|LookupEnv|env\.\w+)\("|process\.env\.|import\.meta\.env\.)((?:SAUTI|VITE)_[A-Z0-9_]+)')


def tracked(*patterns):
    out = subprocess.run(["git", "ls-files", "-z", "--", *patterns], cwd=ROOT, check=True,
                         capture_output=True, text=True).stdout
    return [f for f in out.split("\0") if f]


def number(path):
    return int(re.match(r"(?:ADR-)?(\d+)", Path(path).name)[1])


def unnamed(names, page):
    """The names that the page does not have as a whole word."""
    return [n for n in sorted(names) if not re.search(rf"(?<![\w-]){re.escape(n)}(?![\w-])", page)]


class DocumentsFollowTheCodeTest(unittest.TestCase):
    def names(self, doc, names):
        self.assertTrue(names, "nothing to look for: the pattern is wrong")
        self.assertEqual(unnamed(names, (ROOT / doc).read_text()), [], f"{doc} does not name these")

    def test_the_index_links_every_page(self):
        pages = {f.removeprefix("docs/") for f in tracked("docs/*.md")
                 if not f.startswith(("docs/adr/ADR-", "docs/superpowers/")) and f != "docs/README.md"}
        self.names("docs/README.md", pages)

    def test_the_layout_has_every_program(self):
        self.names("docs/reference/repository-layout.md", {"cmd/" + f.split("/")[1] for f in tracked("cmd/*/main.go")})

    def test_the_reference_has_every_configuration_file(self):
        self.names("docs/reference/configuration.md", set(tracked("config/*.yaml")))

    def test_the_reference_has_every_environment_variable(self):
        sources = tracked("cmd/*.go", "internal/*.go", "web/console/vite.config.ts", "web/console/src/*.tsx")
        code = "".join((ROOT / f).read_text() for f in sources if not f.endswith("_test.go"))
        self.names("docs/reference/environment.md", set(READS_ENV.findall(code)))

    def test_the_record_has_every_decision_and_migration(self):
        adrs = {Path(f).name for f in tracked("docs/adr/ADR-*.md") if number(f) >= FIRST_ADR}
        migrations = {Path(f).stem for f in tracked("db/*/migrations/*.sql")
                      if number(f) > LAST_MIGRATION_BEFORE[f.split("/")[1]]}
        self.names("docs/reference/design-changes.md", adrs | migrations)

    def test_a_missing_name_is_found(self):
        self.assertEqual(unnamed({"cmd/demo", "cmd/asr-eval"}, "`cmd/demo-old/` and `cmd/asr-eval/`"), ["cmd/demo"])


if __name__ == "__main__":
    unittest.main()
