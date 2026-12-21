#!/usr/bin/env python3
"""Tests for scripts/octo_build_recipe.py.

The app image is built on the deployment network from this recipe, and the
recipe refuses to render when the upstream Dockerfile moves its anchors. A
Dockerfile change that adds or removes a Rust stage has to fail here, on every
PR, instead of in the middle of a release: `python3 scripts/test_octo_build_recipe.py`.
"""

import importlib.util
import re
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "scripts" / "octo_build_recipe.py"
spec = importlib.util.spec_from_file_location("octo_build_recipe", SCRIPT)
recipe = importlib.util.module_from_spec(spec)
spec.loader.exec_module(recipe)

DOCKERFILE = ROOT / "docker" / "Dockerfile.app"
ANCHOR = "ENV RUSTUP_HOME=/usr/local/rustup CARGO_HOME=/usr/local/cargo"
RUST_MIRRORS = "ENV RUSTUP_DIST_SERVER=https://rsproxy.cn RUSTUP_UPDATE_ROOT=https://rsproxy.cn/rustup"
CARGO_MIRROR = "RUN mkdir -p /usr/local/cargo && printf "
APT_MIRROR = "sed -i 's|http://deb.debian.org|http://mirrors.tuna.tsinghua.edu.cn|g' /etc/apt/sources.list.d/debian.sources && apt-get update"


def synthetic(anchors):
    return "FROM base\nRUN apt-get update\n" + (ANCHOR + "\nRUN true\n") * anchors


def split_stages(text):
    """(named stages by name, lines of the final unnamed stage)."""
    named, current, final = {}, None, []
    for line in text.splitlines():
        if line.startswith("FROM "):
            current = line.rsplit(" AS ", 1)[1].strip() if " AS " in line else None
            if current is not None:
                named[current] = []
                continue
        (named[current] if current is not None else final).append(line)
    return named, final


def assert_mirrored(case, lines):
    """Each Rust anchor is followed by the toolchain and crate mirrors, and
    every package update goes to the mirror first."""
    anchors = [i for i, line in enumerate(lines) if line == ANCHOR]
    updates = [line for line in lines if "apt-get update" in line]
    case.assertTrue(updates)
    for line in updates:
        case.assertIn(APT_MIRROR, line)
    for index in anchors:
        case.assertEqual(lines[index + 1], RUST_MIRRORS)
        case.assertTrue(lines[index + 2].startswith(CARGO_MIRROR))
    return len(anchors)


class Render(unittest.TestCase):
    def setUp(self):
        self.source = DOCKERFILE.read_text(encoding="utf-8")

    def test_both_rust_stages_get_the_mirrors(self):
        before, _ = split_stages(self.source)
        after, _ = split_stages(recipe.render(self.source))
        self.assertEqual(sorted(before), ["browserskill", "builder"])
        self.assertEqual(sorted(after), sorted(before))
        for name in ("browserskill", "builder"):
            self.assertEqual(assert_mirrored(self, after[name]), 1, name)
            # Only the mirror lines were added; the stage's own steps are intact.
            removed = [line for line in after[name] if line not in (RUST_MIRRORS,) and not line.startswith(CARGO_MIRROR)]
            self.assertEqual(
                [line.replace(APT_MIRROR, "apt-get update") for line in removed],
                before[name],
                name,
            )

    def test_runtime_stage_only_changes_the_package_source(self):
        before, _ = split_stages(self.source)
        after, final = split_stages(recipe.render(self.source))
        self.assertEqual(assert_mirrored(self, final), 0)
        self.assertNotIn(RUST_MIRRORS, final)
        self.assertEqual([line.replace(APT_MIRROR, "apt-get update") for line in final], split_stages(self.source)[1])
        self.assertEqual(after.keys(), before.keys())

    def test_no_package_update_is_left_on_the_default_source(self):
        rendered = recipe.render(self.source)
        self.assertEqual(rendered.count("apt-get update"), rendered.count(APT_MIRROR))

    def test_cache_parser_layout_keeps_the_parser_before_the_source_copy(self):
        rendered = recipe.render(self.source, cache_parser=True)
        self.assertEqual(rendered.count("COPY . .\n"), 1)
        order = [
            "COPY third_party/anydoc-go third_party/anydoc-go",
            "# Link the anydoc parser engine",
            "./scripts/build-anydoc-lib.sh",
            "COPY . .\n",
            "make build-prod",
        ]
        positions = [rendered.index(item) for item in order]
        self.assertEqual(positions, sorted(positions))


class BuildContracts(unittest.TestCase):
    def test_upstream_docker_jobs_are_read_only_and_pinned(self):
        workflow = (ROOT / ".github/workflows/docker-image.yml").read_text(encoding="utf-8")
        self.assertRegex(workflow, r"(?m)^permissions:\n  contents: read\n\n")
        self.assertEqual(len(re.findall(r"(?m)^\s*permissions:", workflow)), 1)
        self.assertNotIn("ubuntu-latest", workflow)
        actions = re.findall(r"(?m)^\s*uses: (.+)$", workflow)
        self.assertTrue(actions)
        for action in actions:
            self.assertRegex(action, r"^[\w.-]+/[\w.-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$")
        self.assertEqual(workflow.count("uses: actions/checkout@"),
                         workflow.count("persist-credentials: false"))

    """Static checks only. Runtime identity and cache hits need isolated images."""

    def assert_order(self, source, *steps):
        body = "\n".join(line for line in source.splitlines() if not line.lstrip().startswith("#"))
        for step in steps:
            self.assertIn(step, body, step)
            body = body.split(step, 1)[1]

    def test_migrate_tracks_the_go_module_and_checksum_database(self):
        module = "github.com/golang-migrate/migrate/v4"
        manifest = (ROOT / "go.mod").read_text(encoding="utf-8")
        pins = re.findall(r"(?m)^[ \t]*(?:require\s+)?" + re.escape(module) + r"\s+(v\S+)", manifest)
        self.assertEqual(len(pins), 1)
        hint = (ROOT / "scripts/migrate.sh").read_text(encoding="utf-8")
        self.assertIn(module + "/cmd/migrate@" + pins[0] + '"', hint)
        build = (ROOT / "scripts/build_images.sh").read_text(encoding="utf-8")
        self.assertIn('--build-arg GOSUMDB_ARG=${GOSUMDB:-"sum.golang.org"}', build)
        app = DOCKERFILE.read_text(encoding="utf-8")
        for cache in (False, True):
            with self.subTest(cache_parser=cache):
                named, _ = split_stages(recipe.render(app, cache_parser=cache))
                builder = "\n".join(s for s in named["builder"] if not s.lstrip().startswith("#"))
                self.assert_order(builder, "ARG GOSUMDB_ARG=sum.golang.org", "ENV GOSUMDB=${GOSUMDB_ARG}",
                                  "go install", module + "/cmd/migrate@" + pins[0], "go mod download")
                self.assertEqual(re.findall(re.escape(module) + r"""/cmd/migrate@([^\s"'\\]+)""", builder), pins)

    def test_reader_pins_uv_before_sync(self):
        source = (ROOT / "docker/Dockerfile.docreader").read_text(encoding="utf-8")
        named, _ = split_stages(source)
        builder = "\n".join(s for s in named["builder"] if not s.lstrip().startswith("#"))
        workflow = (ROOT / ".github/workflows/docreader.yml").read_text(encoding="utf-8")
        pins = re.findall(r"""uses:\s*astral-sh/setup-uv@\S+\s+with:\s+version:\s*["']?(\d+\.\d+\.\d+)["']?\s""",
                          workflow)
        self.assertEqual(len(pins), 1)
        version = pins[0]
        if "${UV_VERSION}" in builder:
            self.assert_order(builder, "ARG UV_VERSION=" + version, "uv==${UV_VERSION}")
            builder = builder.replace("${UV_VERSION}", version)
        self.assert_order(builder, "pip install", "uv==" + version, "uv sync --locked")
        self.assertEqual(re.findall(r"""uv==([^\s"'\\]+)""", builder), [version])

    def test_lock_inputs_precede_source_and_commit_arguments(self):
        for cache in (False, True):
            with self.subTest(cache_parser=cache):
                app = recipe.render(DOCKERFILE.read_text(encoding="utf-8"), cache_parser=cache)
                self.assert_order(app, "COPY go.mod go.sum", "COPY third_party/anydoc-go/go.mod",
                                  "target=/go/pkg/mod go mod download", "COPY . .", "ARG VERSION_ARG",
                                  "ARG COMMIT_ID_ARG", "make build-prod", "COPY --from=builder /app/config",
                                  "COPY --from=builder /app/migrations")
        ui = (ROOT / "frontend/Dockerfile").read_text(encoding="utf-8")
        self.assert_order(ui, "COPY package.json package-lock.json", "npm ci", "COPY . .",
                          "ARG VITE_FRONTEND_COMMIT", "npm run build", "/usr/share/nginx/html")
        reader = (ROOT / "docker/Dockerfile.docreader").read_text(encoding="utf-8")
        self.assert_order(reader, "COPY docreader/pyproject.toml docreader/uv.lock", "uv sync --locked",
                          "COPY docreader docreader", "ARG VERSION_ARG", "ARG COMMIT_ID_ARG",
                          "COPY --from=builder /app/docreader", "USER 10001:10001")

    def test_migration_is_opt_in_and_uses_the_app_image(self):
        # Check the source template, never an operator's resolved credentials.
        services, current = {}, None
        for line in (ROOT / "deploy/octo/compose.yaml").read_text(encoding="utf-8").splitlines():
            if line == "services:":
                current = None
            elif line.startswith(("networks:", "volumes:")):
                break
            elif line.startswith("  ") and not line.startswith("   ") and line.endswith(":"):
                current = services.setdefault(line.strip()[:-1], [])
            elif line.startswith("    ") and current is not None:
                current.append(line.strip())
        app, migrate = services["app"], services["migrate"]
        image = [line for line in app if line.startswith("image:")]
        self.assertEqual(len(image), 1)
        self.assertIn("OCTO_APP_IMAGE", image[0])
        self.assertEqual(image, [line for line in migrate if line.startswith("image:")])
        self.assertIn('profiles: ["migrate"]', migrate)
        self.assertIn('entrypoint: ["/usr/local/bin/octo-migrate"]', migrate)
        self.assertIn('command: ["up"]', migrate)
        self.assertIn('- DB_HOST=postgres', migrate)
        self.assertNotIn('postgres://', ' '.join(migrate))
        app_recipe = DOCKERFILE.read_text(encoding="utf-8")
        self.assertIn('go build -o /go/bin/octo-migrate ./cmd/octo-migrate', app_recipe)
        self.assertIn('COPY --from=builder /go/bin/octo-migrate /usr/local/bin/', app_recipe)
        for key in ("AUTO_MIGRATE", "AUTO_RECOVER_DIRTY"):
            self.assertEqual([s for s in app if s.startswith(f"- {key}=")], [f"- {key}=${{{key}:-false}}"])


class Anchors(unittest.TestCase):
    def test_two_anchors_render(self):
        rendered = recipe.render(synthetic(2))
        self.assertEqual(rendered.count(RUST_MIRRORS), 2)
        self.assertEqual(rendered.count("apt-get update"), rendered.count(APT_MIRROR))

    def test_a_moved_or_missing_anchor_is_rejected(self):
        for anchors in (0, 1, 3):
            with self.subTest(anchors=anchors), self.assertRaises(ValueError):
                recipe.render(synthetic(anchors))


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    unittest.main()
