"""The reference pages name what the repository holds.

A reader of the documents finds each page from docs/README.md, each program in
the layout, each configuration file and environment variable in its reference,
and each decision and migration in the record of design changes. The Go tests
do the same for what only the code knows: the privileges in stores.md
(internal/platform/pg), the entry types in events.md (internal/audit) and the
roles in api.md (internal/platform/consoleapi).

The tutorial and the console image are also held to what the programs need to
start.
"""
import re
import subprocess
import unittest
from pathlib import Path

from governance.tests.helpers import ROOT

# The record of design changes begins here. What is older is in the ADRs only.
FIRST_ADR = 60
LAST_MIGRATION_BEFORE = {"analytic": 2, "audit": 3, "linkage": 2, "media": 2, "operational": 48}
# A variable without which a program does not start.
REQUIRES_ENV = re.compile(r'env\.Required\("(SAUTI_[A-Z0-9_]+)|env: (SAUTI_[A-Z0-9_]+) must be')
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


def go_files(*patterns):
    return [f for f in tracked(*patterns) if not f.endswith("_test.go")]


def environment():
    """The rows of the environment reference: cells, by the variables of the first one."""
    rows = [[c.strip() for c in re.split(r"(?<!\\)\|", line.strip().strip("|"))]
            for line in (ROOT / "docs/reference/environment.md").read_text().splitlines() if line.startswith("| `")]
    return {name: row for row in rows for name in re.findall(r"`([A-Z0-9_]+)`", row[0])}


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

    def test_a_required_variable_has_no_default(self):
        rows = environment()
        required = {name for f in go_files("cmd/*.go", "internal/*.go")
                    for found in REQUIRES_ENV.findall((ROOT / f).read_text()) for name in found if name}
        self.assertIn("SAUTI_ENV", required)
        self.assertEqual([n for n in sorted(required) if not rows[n][-1].startswith("—") and "required" not in rows[n][-1]], [],
                         "the reference gives these a default, and a program refuses to start without them")

    def test_each_variable_names_the_programs_that_read_it(self):
        rows = environment()
        problems = []
        for f in go_files("cmd/*.go"):
            program = f.split("/")[1]
            for name in set(READS_ENV.findall((ROOT / f).read_text())):
                row = rows.get(name)  # a variable that is gone, or that serves another, is only mentioned
                if row and row[1] != "all" and unnamed([program], " ".join(row)):
                    problems.append(f"{name}: read by {program}")
        self.assertEqual(sorted(problems), [], "docs/reference/environment.md does not say so")

    def test_the_tutorial_loads_what_intake_needs(self):
        text = (ROOT / "docs/tutorials/local-development.md").read_text()
        steps = ["sautictl dev-bootstrap", "sautictl dev-keygen", "sautictl gazetteer load", "./cmd/intake-gw"]
        self.assertEqual([s for s in steps if s not in text], [])
        self.assertEqual(sorted(steps, key=text.index), steps, "intake-gw starts only after these steps, in this order")

    def test_the_console_image_holds_what_the_console_reads(self):
        image = (ROOT / "deploy/console-api/Dockerfile").read_text().split("\nFROM ")[-1]
        settings = dict(re.findall(r"(SAUTI_[A-Z_]+)=(\S+)", image))
        copied = dict(re.findall(r"^COPY (?!--from)(\S+?)/? (\S+?)/?$", image, re.M))
        self.assertEqual(copied.get("config"), settings["SAUTI_CONFIG_DIR"])
        # caseDesk (cmd/console-api) reads the signed rules while ems_phoned_cases is on.
        self.assertEqual(copied.get("triage-rules"), settings.get("SAUTI_RULES_ROOT", "/app") + "/triage-rules")
        # An exposed port that only the container itself reaches misleads, and
        # `run --publish-all` would publish health and metrics.
        self.assertTrue(settings["SAUTI_ADMIN_ADDR"].startswith("127.0.0.1:"))
        self.assertEqual(re.findall(r"^EXPOSE (.+)$", image, re.M), [settings["SAUTI_HTTP_ADDR"].removeprefix(":")])

    def test_the_record_has_every_decision_and_migration(self):
        adrs = {Path(f).name for f in tracked("docs/adr/ADR-*.md") if number(f) >= FIRST_ADR}
        migrations = {Path(f).stem for f in tracked("db/*/migrations/*.sql")
                      if number(f) > LAST_MIGRATION_BEFORE[f.split("/")[1]]}
        self.names("docs/reference/design-changes.md", adrs | migrations)

    def test_a_missing_name_is_found(self):
        self.assertEqual(unnamed({"cmd/demo", "cmd/asr-eval"}, "`cmd/demo-old/` and `cmd/asr-eval/`"), ["cmd/demo"])


if __name__ == "__main__":
    unittest.main()
