"""Read-only preflight for an existing Octo Compose project. Never calls Docker."""
import argparse
import json
from pathlib import Path
import re
import sys

# Mount destinations are stable even when an old project renamed a volume.
DATA = {"app": "/data/files", "postgres": "/var/lib/postgresql/data",
        "redis": "/data"}
KEYS = ("DB_PASSWORD", "REDIS_PASSWORD", "SYSTEM_AES_KEY")
ANCHORED = (*KEYS, "DB_USER", "DB_HOST", "DB_NAME", "DB_PORT", "SYSTEM_SIGNING_KEY", "JWT_SECRET")


def check(condition, message):
    if not condition:
        raise ValueError(message)


def effective_graph_engine(env):
    """Match the application default and the legacy opt-out on rendered app variables."""
    engine = (env.get("GRAPH_ENGINE") or "").strip().lower()
    if engine:
        return engine
    disabled = (env.get("NEO4J_ENABLE") or "").strip().lower() == "false"
    return "disabled" if disabled else "postgres"


class UnsupportedRetrieveDriver(ValueError):
    """Safe diagnostic which never includes values from the deployment snapshot."""


def resources(config):
    services = config["services"]
    network = config["networks"]["octo-network"]["name"]
    mounts = {}
    for service, required in DATA.items():
        spec = services[service]
        check("octo-network" in spec["networks"], "服务网络缺失")
        for mount in spec.get("volumes", []):
            kind = mount["type"]
            source = mount["source"]
            if kind == "volume":
                source = config["volumes"][source]["name"]
            check(kind in ("volume", "bind") and source, "未知挂载或匿名卷")
            key = (service, mount["target"])
            check(key not in mounts, "重复挂载")
            mounts[key] = (kind, source, bool(mount.get("read_only", False)))
        check((service, required) in mounts, "缺少持久化挂载")
    env = services["app"]["environment"]
    check(network and all(env.get(key) for key in (*KEYS, "DB_HOST", "DB_USER", "DB_NAME", "DB_PORT")),
          "缺少网络、数据库身份或必要凭据")
    return network, mounts, env


def verify(project, before, candidate, containers, database, others):
    check(project and before["name"] == candidate["name"] == project, "项目名不匹配")
    network, mounts, env = resources(candidate)
    check(effective_graph_engine(env) in ("postgres", "disabled"), "不支持的图谱引擎")
    db_driver = (env.get("DB_DRIVER") or "postgres").strip().lower()
    sql_drivers = {"postgres", "sqlite"}
    if db_driver not in sql_drivers:
        raise UnsupportedRetrieveDriver("DB_DRIVER 必须是 postgres 或 sqlite")
    raw = env.get("RETRIEVE_DRIVER")
    if raw:
        drivers = {driver.strip() for driver in raw.split(",")}
        # Both SQL retrievers use the application connection, with dialect-specific DDL.
        if drivers.intersection(sql_drivers) != {db_driver}:
            raise UnsupportedRetrieveDriver(f"RETRIEVE_DRIVER 必须包含 {db_driver} 且不能混用其他 SQL 驱动")
    old_network, old_mounts, old_env = resources(before)
    check((network, mounts) == (old_network, old_mounts), "网络或挂载发生变化")
    check(all(env.get(key) == old_env.get(key) for key in ANCHORED), "数据库身份或密钥发生变化")
    check(all(env.get(key) == "false" for key in ("AUTO_MIGRATE", "AUTO_RECOVER_DIRTY")),
          "禁止自动迁移或自动恢复 dirty")
    check(re.fullmatch(r"[1-9][0-9]*[|]f[|][1-9][0-9]*", database.strip()),
          "旧库为空、迁移状态异常或无法核实")
    seen = set()
    for item in containers:
        labels = item["Config"]["Labels"]
        check(labels["com.docker.compose.project"] == project, "容器来自其他项目")
        service = labels["com.docker.compose.service"]
        if service not in DATA:
            continue
        check(service not in seen and network in item["NetworkSettings"]["Networks"], "运行实例或网络不匹配")
        seen.add(service)
        actual = {(service, m["Destination"]):
                  (m["Type"], m["Name"] if m["Type"] == "volume" else m["Source"], not m["RW"])
                  for m in item["Mounts"]}
        check(actual == {k: v for k, v in mounts.items() if k[0] == service}, "实际挂载与配置不匹配")
    check(seen == set(DATA), "原有服务缺失")
    for other in others:
        other_network, other_mounts, other_env = resources(other)
        check(other["name"] != project and other_network != network, "多环境共用项目或网络")
        names = {value[:2] for value in mounts.values()}
        check(not names.intersection(value[:2] for value in other_mounts.values()), "多环境共用挂载")
        check(not {env[key] for key in KEYS}.intersection(other_env[key] for key in KEYS), "多环境共用凭据")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project", required=True)
    for item in ("before", "candidate", "containers", "database"):
        parser.add_argument("--" + item, required=True, type=Path)
    parser.add_argument("--other", action="append", type=Path, default=[])
    args = parser.parse_args()

    def read(path):
        return json.loads(path.read_text(encoding="utf-8"))

    try:
        verify(args.project, read(args.before), read(args.candidate), read(args.containers),
               args.database.read_text(encoding="utf-8"), [read(p) for p in args.other])
    except UnsupportedRetrieveDriver as exc:
        print(f"拒绝继续。{exc}", file=sys.stderr)
        return 1
    except (OSError, ValueError, TypeError, KeyError, AttributeError):
        # Errors from JSON parsing, paths and arbitrary keys may contain secrets.
        print("拒绝继续。请核对快照完整性、项目、网络、卷、凭据与旧库状态。", file=sys.stderr)
        return 1
    print(f"已有项目核对通过，已比对其他环境 {len(args.other)} 个。未启动服务。")
    return 0


if __name__ == "__main__":
    sys.exit(main())
