"""Offline snapshots only. No Docker socket, user configuration or credentials."""
from copy import deepcopy
import unittest

import compose_guard as guard


def fixture(name):
    network = name + "_net"
    result = {"name": name, "networks": {"octo-network": {"name": network}}, "volumes": {}, "services": {}}
    containers = []
    for service, target in guard.DATA.items():
        volume = name + "_" + service
        result["volumes"][service] = {"name": volume}
        result["services"][service] = {"networks": {"octo-network": None}, "volumes": [
            {"type": "volume", "source": service, "target": target}]}
        containers.append({"Config": {"Labels": {"com.docker.compose.project": name,
                                                  "com.docker.compose.service": service}},
                           "NetworkSettings": {"Networks": {network: {}}},
                           "Mounts": [{"Type": "volume", "Name": volume, "Destination": target, "RW": True}]})
    env = {key: name + key for key in guard.ANCHORED}
    env.update(AUTO_MIGRATE="false", AUTO_RECOVER_DIRTY="false")
    result["services"]["app"]["environment"] = env
    return result, containers


class GuardTests(unittest.TestCase):
    def setUp(self):
        self.before, self.containers = fixture("legacy")
        self.candidate = deepcopy(self.before)
        self.others = [fixture(name)[0] for name in ("dev", "test")]

    def verify(self, state="171|f|4"):
        guard.verify("legacy", self.before, self.candidate, self.containers, state, self.others)

    def test_image_change_preserves_legacy_mounts(self):
        self.candidate["services"]["app"]["image"] = "new-build"
        self.verify()

    def test_refuse_new_volume_or_project(self):
        self.candidate["volumes"]["postgres"]["name"] = "new-volume"
        with self.assertRaises(ValueError):
            self.verify()
        self.candidate = deepcopy(self.before)
        self.candidate["name"] = "new-project"
        with self.assertRaises(ValueError):
            self.verify()

    def test_actual_runtime_is_authoritative(self):
        self.containers[0]["Mounts"][0]["Name"] = "other"
        with self.assertRaises(ValueError):
            self.verify()
        self.containers.pop(0)
        with self.assertRaises(ValueError):
            self.verify()

    def test_exclude_other_environments(self):
        self.others[0]["volumes"]["redis"]["name"] = "legacy_redis"
        with self.assertRaises(ValueError):
            self.verify()
        self.others.pop(0)
        self.others[0]["services"]["app"]["environment"]["SYSTEM_AES_KEY"] = "legacySYSTEM_AES_KEY"
        with self.assertRaises(ValueError):
            self.verify()

    def test_empty_or_dirty_database(self):
        for state in ("", "1|t|2", "1|f|0", "1|f|1\n2|f|1"):
            with self.subTest(state=state), self.assertRaises(ValueError):
                self.verify(state)

    def test_forbid_surprise_migration_and_identity_change(self):
        for key in ("AUTO_MIGRATE", "AUTO_RECOVER_DIRTY", "DB_NAME", "DB_HOST", "SYSTEM_AES_KEY"):
            self.candidate = deepcopy(self.before)
            self.candidate["services"]["app"]["environment"][key] = "true"
            with self.subTest(key=key), self.assertRaises(ValueError):
                self.verify()


if __name__ == "__main__":
    unittest.main()
