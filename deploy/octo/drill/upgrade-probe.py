"""HTTP and gRPC probes transmitted via stdin to disposable containers only."""
import json
import os
from pathlib import Path
import re
import time
import urllib.error
import urllib.request

# Arguments are injected into this module in memory (never via docker argv).
if __name__ != "__main__" or "params" not in globals() or not __debug__:
    raise SystemExit("use the isolated drill runner")


def parse_document():
    import grpc
    from docreader.proto import docreader_pb2 as pb, docreader_pb2_grpc as rpc

    assert os.getuid() == 10001
    with grpc.insecure_channel("127.0.0.1:50051") as channel:
        grpc.channel_ready_future(channel).result(timeout=60)
        reader = rpc.DocReaderStub(channel)
        assert reader.GetInfo(pb.GetInfoRequest(), timeout=10).commit_id == params["sha"]
        response = reader.Read(pb.ReadRequest(file_name="fixture.md", file_type="md",
                                              file_content=b"# Drill\n\nlegacy-reference"), timeout=40)
        assert not response.error and "legacy-reference" in response.markdown_content


def web():
    token = ""
    mode, sha = params["mode"], params["sha"]
    assert os.getenv("AUTO_MIGRATE") == os.getenv("AUTO_RECOVER_DIRTY") == "false"
    assert os.getenv("OCTO_PRESERVE_DELETING_KNOWLEDGE") == "false"
    assert os.getenv("DISABLE_REGISTRATION") == ("false" if mode == "seed" else "true")
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def fetch(url, body=None, expected=200):
        req = urllib.request.Request(url)
        if token:
            req.add_header("Authorization", "Bearer " + token)
        if body is not None:
            req.add_header("Content-Type", "application/json")
            req.data = json.dumps(body).encode()
        try:
            response = opener.open(req, timeout=20)
        except urllib.error.HTTPError as e:
            response = e
        with response:
            if response.status != expected:
                raise RuntimeError(f"{req.get_method()} {req.selector} got {response.status}, expected {expected}")
            return response.read()

    def api(path, *args, **kw):
        return json.loads(fetch(endpoint + "/api/v1" + path, *args, **kw))

    fetch("http://localhost:8080/health")
    for host in ("frontend", params["gateway"]):
        endpoint = "http://" + host
        for attempt in range(30):
            try:
                page = fetch(endpoint + "/").decode()
                break
            except (urllib.error.URLError, RuntimeError):
                if attempt == 29:
                    raise
                time.sleep(1)
        assets = re.findall(r'src="(/assets/[^"]+\.js)"', page)
        assert assets and fetch(endpoint + assets[0])
        fetch(endpoint + "/api/v1/knowledge-bases", expected=401)
    login = {"email": "restore@example.com", "password": params["password"]}
    fetch(endpoint + "/api/v1/auth/register", dict(login, username="drill-user"),
          expected=201 if mode == "seed" else 403)
    auth = api("/auth/login", login)
    token = auth["token"]
    assert token and auth["active_tenant"]["id"]
    info = api("/system/info")["data"]
    assert info["commit_id"] == sha and info["docreader_commit_id"] == sha
    assert not info.get("db_migration_failed")
    marker = Path("/data/files/old-fixture.md")
    delta = Path("/data/files/new-fixture.md")
    if mode == "seed":
        marker.write_text("legacy-reference")
    else:
        assert marker.read_text() == "legacy-reference"
        assert api("/sessions/" + params["session"])["data"]["title"] == "seed"
        messages = api("/messages/" + params["session"] + "/load?limit=10")["data"]
        assert any(m["content"] == "old-answer" for m in messages)
        assert "legacy-kb" in json.dumps(api("/knowledge-bases"))
        assert not delta.exists()
        if mode == "candidate":
            delta.write_text("candidate-only")
    session = api("/sessions", {"title": mode}, 201)["data"]["id"]
    assert api("/sessions/" + session)["data"]["id"] == session
    print(json.dumps({"session": session, "tenant": auth["active_tenant"]["id"], "user": auth["user"]["id"]}))


if params["mode"] == "reader":
    parse_document()
else:
    web()
