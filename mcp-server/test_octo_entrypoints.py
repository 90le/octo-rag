"""Octo launchers preserve the standalone MCP server's existing wire surface."""

import asyncio
import json
import os
import re
import subprocess
import sys
import unittest
from pathlib import Path

from octo_mcp_config import DEFAULT_BASE_URL, DISPLAY_NAME, VERSION, read_connection


HERE = Path(__file__).resolve().parent


def clean_env():
    return {
        key: value for key, value in os.environ.items()
        if not key.startswith(("WEKNORA_", "OCTO_MCP_", "MCP_"))
    }


class ConnectionTest(unittest.TestCase):
    def test_default_does_not_consume_another_product_key(self):
        connection = read_connection({"OCTO_TOKEN": "unused", "OCTO_RAG_API_KEY": "unused"})
        self.assertEqual(connection.base_url, DEFAULT_BASE_URL)
        self.assertEqual(connection.api_key, "")
        self.assertTrue(connection.verify_ssl)

    def test_previous_profile_is_supported(self):
        connection = read_connection({
            "WEKNORA_BASE_URL": "https://legacy.example/api/v1",
            "WEKNORA_API_KEY": "legacy-value",
            "WEKNORA_CHAT_TIMEOUT": "81",
            "WEKNORA_API_TIMEOUT": "76",
        })
        self.assertEqual(connection.base_url, "https://legacy.example/api/v1")
        self.assertEqual(connection.api_key, "legacy-value")
        self.assertEqual((connection.chat_timeout, connection.api_timeout), (81, 76))

    def test_profiles_never_mix_even_with_empty_overrides(self):
        old = {
            "WEKNORA_BASE_URL": "https://legacy.example/api/v1",
            "WEKNORA_API_KEY": "legacy-only",
            "WEKNORA_CHAT_TIMEOUT": "49",
            "WEKNORA_API_TIMEOUT": "33",
            "WEKNORA_VERIFY_SSL": "false",
        }
        destination = "https://octo.example/api/v1"
        for preferred in (
            {"OCTO_MCP_BASE_URL": destination},
            {"OCTO_MCP_API_KEY": "new-only"},
            {"OCTO_MCP_API_KEY": ""},
            {"OCTO_MCP_VERIFY_SSL": ""},
            {"OCTO_MCP_CHAT_TIMEOUT": "60"},
        ):
            with self.subTest(preferred=sorted(preferred)):
                c = read_connection({**old, **preferred})
                self.assertEqual(c.base_url, preferred.get("OCTO_MCP_BASE_URL", DEFAULT_BASE_URL))
                self.assertEqual(c.api_key, preferred.get("OCTO_MCP_API_KEY", ""))
                self.assertEqual(c.chat_timeout, int(preferred.get("OCTO_MCP_CHAT_TIMEOUT", 300)))
                self.assertEqual(c.api_timeout, 300)
                self.assertTrue(c.verify_ssl)

    def test_timeout_fallback_and_private_values(self):
        with self.assertLogs("octo_mcp_config", level="WARNING") as captured:
            c = read_connection({
                "OCTO_MCP_API_KEY": "not-for-logs",
                "OCTO_MCP_BASE_URL": "https://octo.example/api/v1",
                "OCTO_MCP_CHAT_TIMEOUT": "invalid",
                "OCTO_MCP_API_TIMEOUT": "90",
            })
        self.assertEqual((c.chat_timeout, c.api_timeout), (300, 90))
        self.assertIn("OCTO_MCP_CHAT_TIMEOUT", captured.output[0])
        for value in (c.api_key, c.base_url):
            self.assertNotIn(value, repr(c))
            self.assertNotIn(value, captured.output[0])


class OctoLaunchTest(unittest.TestCase):
    def test_shared_registry_and_public_imports(self):
        import octo_mcp_server as octo
        import weknora_mcp_server as previous

        self.assertIs(octo.OctoClient, previous.WeKnoraClient)
        self.assertIs(octo.mcp, previous.mcp)
        self.assertIs(octo.run, previous.run)
        self.assertEqual(octo.__version__, VERSION)
        self.assertEqual(octo.mcp.name, "octo-mcp-server")
        project = (HERE / "pyproject.toml").read_text(encoding="utf-8")
        self.assertIn('name = "octo-mcp-server"', project)
        self.assertIn(f'version = "{VERSION}"', project)
        self.assertIn('octo-mcp-server = "main:sync_main"', project)
        self.assertIn('weknora-mcp-server = "main:sync_main"', project)
        self.assertIn('weknora-server = "run_server:main"', project)

    def test_cli_check_uses_new_profile_and_only_reports_presence(self):
        env = {
            **clean_env(),
            "PYTHONIOENCODING": "utf-8",
            "WEKNORA_API_KEY": "legacy-sentinel",
            "OCTO_MCP_BASE_URL": "https://octo.example/api/v1",
        }
        process = subprocess.run(
            [sys.executable, "-m", "octo_mcp_server", "--check-only"],
            cwd=HERE, env=env, capture_output=True, encoding="utf-8", timeout=20,
        )
        self.assertEqual(process.returncode, 0, process.stderr)
        self.assertEqual(process.stdout, "")
        self.assertIn(DISPLAY_NAME, process.stderr)
        self.assertIn("OCTO_MCP_API_KEY 未设置", process.stderr)
        self.assertNotIn("legacy-sentinel", process.stderr)
        self.assertNotIn("octo.example", process.stderr)

    def test_host_example_matches_the_local_entrypoint(self):
        config = (HERE / "MCP_CONFIG.md").read_text(encoding="utf-8")
        example = json.loads(config.split("```json\n", 1)[1].split("```", 1)[0])
        launch = example["mcpServers"]["octo"]
        self.assertEqual(launch["command"], "uv")
        self.assertEqual(launch["args"][:2], ["run", "--project"])
        self.assertTrue(launch["args"][2].endswith("/mcp-server"))
        self.assertEqual(launch["args"][3:], ["--locked", "octo-mcp-server"])
        self.assertEqual(set(launch["env"]), {"OCTO_MCP_BASE_URL"})

    def test_new_stdio_module_lists_the_original_tools(self):
        from mcp import ClientSession, StdioServerParameters
        from mcp.client.stdio import stdio_client

        async def list_tools():
            params = StdioServerParameters(
                command=sys.executable,
                args=[str(HERE / "octo_mcp_server.py")],
                env={**clean_env(), "OCTO_MCP_BASE_URL": "https://octo.example/api/v1"},
            )
            async with stdio_client(params) as (read, write):
                async with ClientSession(read, write) as session:
                    hello = await session.initialize()
                    self.assertEqual(hello.server_info.name, "octo-mcp-server")
                    self.assertEqual(hello.server_info.version, VERSION)
                    tools = await session.list_tools()
                    return {tool.name: tool.input_schema for tool in tools.tools}

        async def probe():
            return await asyncio.wait_for(list_tools(), timeout=30)

        exposed = asyncio.run(probe())
        self.assertEqual(len(exposed), 32)
        self.assertTrue({"wiki_graph", "chat", "list_knowledge_bases"} <= exposed.keys())

        readme = (HERE / "README.md").read_text(encoding="utf-8")
        table = readme.split("## 工具清单\n", 1)[1].strip().split("\n\n", 1)[0]
        self.assertEqual(set(re.findall(r"`([a-z_]+)`", table)), set(exposed))

        examples = (HERE / "EXAMPLES.md").read_text(encoding="utf-8")
        snippets = re.findall(r"```json\n(.*?)\n```", examples, re.S)
        self.assertTrue(snippets)
        for snippet in snippets:
            example = json.loads(snippet)
            with self.subTest(tool=example["tool"]):
                schema = exposed[example["tool"]]
                keys = example["arguments"].keys()
                self.assertTrue(keys <= schema.get("properties", {}).keys())
                self.assertTrue(set(schema.get("required", [])) <= keys)


if __name__ == "__main__":
    unittest.main()
