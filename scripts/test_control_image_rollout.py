import copy
import json
import unittest
from unittest.mock import patch

import control_image_rollout as rollout


class RolloutTests(unittest.TestCase):
    def setUp(self):
        self.old, self.new = "service-control-v1.7.64", "service-control-v1.7.65"
        self.a, self.b = "sha256:" + "a"*64, "sha256:" + "b"*64
        self.original = rollout.REPO + ":" + self.old
        self.target = rollout.REPO + ":" + self.new + "@" + self.b
        self.current = {
            "metadata": {"uid": "u", "resourceVersion": "1", "generation": 1},
            "spec": {"replicas": 1, "selector": {"matchLabels": {"app": "control"}},
                     "template": {"spec": {"containers": [{
                         "name": rollout.NAME, "image": self.original,
                         "readinessProbe": {"httpGet": {"path": "/readyz/catalog-update-enforced"}},
                         "env": [{"name": "CONTROL_CATALOG_UPDATE_ENFORCE", "value": "true"}]
                     }]}}},
            "status": {"observedGeneration": 1, "readyReplicas": 1, "updatedReplicas": 1,
                       "availableReplicas": 1}
        }
        self.writes = []
        self.mutate_dry_run = False

    def kube(self, *args):
        state = copy.deepcopy(self.current)
        _, c = rollout.container(state["spec"])
        if args[:2] == ("get", "deployment"):
            return state
        if args[:2] == ("get", "pods"):
            digest = self.a if c["image"] == self.original else self.b
            return {"items": [{"metadata": {}, "status": {"containerStatuses": [
                {"name": rollout.NAME, "ready": True, "imageID": rollout.REPO + "@" + digest}]}}]}
        self.assertEqual(args[:4], ("patch", "deployment", rollout.NAME, "--type=json"))
        rv, old, change = json.loads(args[5])
        self.assertEqual(rv["value"], state["metadata"]["resourceVersion"])
        self.assertEqual(old["value"], c["image"])
        self.assertEqual(change["path"], "/spec/template/spec/containers/0/image")
        c["image"] = change["value"]
        if "--dry-run=server" in args:
            if self.mutate_dry_run:
                c["env"] = []
            return state
        self.writes.append(c["image"])
        state["metadata"]["generation"] += 1
        state["metadata"]["resourceVersion"] = str(state["metadata"]["generation"])
        state["status"]["observedGeneration"] = state["metadata"]["generation"]
        self.current = state
        if getattr(self, "lost_response", False):
            raise rollout.subprocess.TimeoutExpired("kubectl", 40)
        return copy.deepcopy(state)

    def deploy(self, wait=None):
        with (patch.object(rollout, "kube", side_effect=self.kube),
              patch.object(rollout.subprocess, "run", side_effect=wait)):
            rollout.rollout(self.old, self.a, self.new, self.b)

    def test_success(self):
        self.deploy()
        self.assertEqual(self.writes, [self.target])

    def test_lost_response(self):
        self.lost_response = True
        self.test_success()

    def test_dry_run_drift(self):
        self.mutate_dry_run = True
        with self.assertRaisesRegex(RuntimeError, "dry-run"):
            self.deploy()
        self.assertEqual(self.writes, [])

    def test_bad_baseline(self):
        self.current["spec"]["template"]["spec"]["containers"][0]["image"] = "other"
        with self.assertRaisesRegex(RuntimeError, "baseline"):
            self.deploy()
        self.assertEqual(self.writes, [])

    def test_failed_rollout_restores_only_image(self):
        expected = copy.deepcopy(self.current["spec"])
        with self.assertRaisesRegex(RuntimeError, "timeout"):
            self.deploy([RuntimeError("timeout"), None])
        self.assertEqual(self.writes, [self.target, self.original])
        self.assertEqual(expected, self.current["spec"])

    def test_other_rollout_blocks_compensation(self):
        def race(*args, **kwargs):
            self.current["metadata"]["generation"] += 1
            raise RuntimeError("timeout")
        with self.assertRaisesRegex(RuntimeError, "refusing rollback"):
            self.deploy(race)
        self.assertEqual(self.writes, [self.target])
