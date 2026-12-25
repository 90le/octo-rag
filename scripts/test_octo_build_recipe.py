#!/usr/bin/env python3
"""Tests for scripts/octo_build_recipe.py and build/CI pinning contracts."""
import importlib.util, re, sys, unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("octo_build_recipe", ROOT / "scripts/octo_build_recipe.py")
recipe = importlib.util.module_from_spec(spec); spec.loader.exec_module(recipe)
DOCKERFILE = ROOT / "docker/Dockerfile.app"
ANCHOR = "ENV RUSTUP_HOME=/usr/local/rustup CARGO_HOME=/usr/local/cargo"
RUST_MIRRORS = "ENV RUSTUP_DIST_SERVER=https://rsproxy.cn RUSTUP_UPDATE_ROOT=https://rsproxy.cn/rustup"
APT_MIRROR = "sed -i 's|http://deb.debian.org|http://mirrors.tuna.tsinghua.edu.cn|g' /etc/apt/sources.list.d/debian.sources && apt-get update"


def split_stages(text):
    named, cur, final = {}, None, []
    for line in text.splitlines():
        if line.startswith("FROM "):
            cur = line.rsplit(" AS ", 1)[1].strip() if " AS " in line else None
            if cur is not None: named[cur] = []; continue
        (named[cur] if cur is not None else final).append(line)
    return named, final


class RenderAndAnchors(unittest.TestCase):
    def setUp(self): self.source = DOCKERFILE.read_text(encoding="utf-8")

    def test_stages_and_cache_parser_render(self):
        before, final_b = split_stages(self.source)
        after, final_a = split_stages(rendered := recipe.render(self.source))
        self.assertEqual(sorted(before), ["browserskill", "builder"]); self.assertEqual(sorted(after), sorted(before))
        for name in ("browserskill", "builder"):
            lines = after[name]; idx = [i for i, l in enumerate(lines) if l == ANCHOR]
            self.assertEqual(len(idx), 1); self.assertEqual(lines[idx[0] + 1], RUST_MIRRORS)
            self.assertTrue(lines[idx[0] + 2].startswith("RUN mkdir -p /usr/local/cargo && printf "))
        self.assertNotIn(RUST_MIRRORS, final_a)
        self.assertEqual([l.replace(APT_MIRROR, "apt-get update") for l in final_a], final_b)
        self.assertEqual(rendered.count("apt-get update"), rendered.count(APT_MIRROR))
        cached = recipe.render(self.source, cache_parser=True)
        order = ["COPY third_party/anydoc-go third_party/anydoc-go", "# Link the anydoc parser engine", "./scripts/build-anydoc-lib.sh", "COPY . .\n", "make build-prod"]
        pos = [cached.index(item) for item in order]; self.assertEqual(pos, sorted(pos))

    def test_synthetic_anchors(self):
        syn = lambda n: "FROM base\nRUN apt-get update\n" + (ANCHOR + "\nRUN true\n") * n
        self.assertEqual(recipe.render(syn(2)).count(RUST_MIRRORS), 2)
        for bad in (0, 1, 3):
            with self.assertRaises(ValueError): recipe.render(syn(bad))


class BuildContracts(unittest.TestCase):
    def assert_order(self, source, *steps):
        body = "\n".join(l for l in source.splitlines() if not l.lstrip().startswith("#"))
        for step in steps: self.assertIn(step, body, step); body = body.split(step, 1)[1]

    def test_upstream_docker_jobs_and_pins(self):
        wf = (ROOT / ".github/workflows/docker-image.yml").read_text(encoding="utf-8")
        self.assertRegex(wf, r"(?m)^permissions:\n  contents: read\n\n"); self.assertNotIn("ubuntu-latest", wf)
        actions = re.findall(r"(?m)^\s*uses: (.+)$", wf); self.assertTrue(actions)
        for a in actions: self.assertRegex(a, r"^[\w.-]+/[\w.-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$")
        self.assertEqual(wf.count("uses: actions/checkout@"), wf.count("persist-credentials: false"))

    def test_migrate_uv_and_lock_ordering(self):
        mod = "github.com/golang-migrate/migrate/v4"
        pins = re.findall(r"(?m)^[ \t]*(?:require\s+)?" + re.escape(mod) + r"\s+(v\S+)", (ROOT / "go.mod").read_text(encoding="utf-8"))
        self.assertEqual(len(pins), 1)
        self.assertIn(mod + "/cmd/migrate@" + pins[0] + '"', (ROOT / "scripts/migrate.sh").read_text(encoding="utf-8"))
        app_src = DOCKERFILE.read_text(encoding="utf-8")
        for c in (False, True):
            r = recipe.render(app_src, cache_parser=c)
            self.assert_order(r, "COPY go.mod go.sum", "COPY third_party/anydoc-go/go.mod", "target=/go/pkg/mod go mod download", "COPY . .", "make build-prod")
        reader = (ROOT / "docker/Dockerfile.docreader").read_text(encoding="utf-8")
        uv_wf = (ROOT / ".github/workflows/docreader.yml").read_text(encoding="utf-8")
        uv_pins = re.findall(r"""uses:\s*astral-sh/setup-uv@\S+\s+with:\s+version:\s*["']?(\d+\.\d+\.\d+)["']?\s""", uv_wf)
        self.assertEqual(len(uv_pins), 1); self.assert_order(reader, "COPY docreader/pyproject.toml docreader/uv.lock", "uv sync --locked", "USER 10001:10001")
        ui = (ROOT / "frontend/Dockerfile").read_text(encoding="utf-8")
        self.assert_order(ui, "COPY package.json package-lock.json", "npm ci", "COPY . .", "npm run build", "/usr/share/nginx/html")

    def test_compose_migration_opt_in(self):
        services, current = {}, None
        for line in (ROOT / "deploy/octo/compose.yaml").read_text(encoding="utf-8").splitlines():
            if line == "services:": current = None
            elif line.startswith(("networks:", "volumes:")): break
            elif line.startswith("  ") and not line.startswith("   ") and line.endswith(":"): current = services.setdefault(line.strip()[:-1], [])
            elif line.startswith("    ") and current is not None: current.append(line.strip())
        app, migrate = services["app"], services["migrate"]
        image = [l for l in app if l.startswith("image:")]
        self.assertEqual(len(image), 1); self.assertIn("OCTO_APP_IMAGE", image[0])
        self.assertEqual(image, [l for l in migrate if l.startswith("image:")])
        self.assertIn('profiles: ["migrate"]', migrate); self.assertIn('entrypoint: ["/usr/local/bin/octo-migrate"]', migrate)
        self.assertIn('command: ["up"]', migrate); self.assertIn("- DB_HOST=postgres", migrate)
        self.assertNotIn("postgres://", " ".join(migrate))
        app_recipe = DOCKERFILE.read_text(encoding="utf-8")
        self.assertIn("go build -o /go/bin/octo-migrate ./cmd/octo-migrate", app_recipe)
        self.assertIn("COPY --from=builder /go/bin/octo-migrate /usr/local/bin/", app_recipe)
        for key in ("AUTO_MIGRATE", "AUTO_RECOVER_DIRTY"):
            self.assertEqual([s for s in app if s.startswith(f"- {key}=")], [f"- {key}=${{{key}:-false}}"])


if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); unittest.main()
