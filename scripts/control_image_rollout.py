"""Roll out only a digest-pinned Control image, preserving the live pod spec."""
import copy
import json
import re
import subprocess
import sys

NAME = "verdantflare-service-control"
REPO = "ghcr.io/verdantflarehub/" + NAME


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def kube(*args):
    return json.loads(subprocess.check_output(
        ["kubectl", "--context", "verdantflare", "-n", "verdantflare",
         "--request-timeout=30s", *args, "-o", "json"], timeout=40))


def read():
    return kube("get", "deployment", NAME)


def container(spec):
    (index,) = [i for i, c in enumerate(spec["template"]["spec"]["containers"])
                if c["name"] == NAME]
    return index, spec["template"]["spec"]["containers"][index]


def verify(state, digest):
    spec, status = state["spec"], state["status"]
    replicas = spec["replicas"]
    require(replicas > 0 and state["metadata"]["generation"] == status["observedGeneration"]
            and all(status.get(k) == replicas for k in
                    ("readyReplicas", "updatedReplicas", "availableReplicas")), "Control not ready")
    labels = spec["selector"]["matchLabels"]
    require(labels and not spec["selector"].get("matchExpressions"), "unsupported selector")
    query = ",".join(f"{k}={v}" for k, v in labels.items())
    pods = kube("get", "pods", "-l", query)["items"]
    active = [p for p in pods if not p["metadata"].get("deletionTimestamp")]
    require(len(active) == replicas, "replica count changed")
    for pod in active:
        (c,) = [c for c in pod["status"]["containerStatuses"] if c["name"] == NAME]
        require(c["ready"] and c["imageID"].removeprefix("docker-pullable://") == REPO + "@" + digest,
                "running Control digest mismatch")
    print("Verified", replicas, "ready Control replicas", digest, flush=True)


def patch(state, image):
    spec = copy.deepcopy(state["spec"])
    index, c = container(spec)
    path = f"/spec/template/spec/containers/{index}/image"
    ops = [{"op": "test", "path": "/metadata/resourceVersion", "value": state["metadata"]["resourceVersion"]},
           {"op": "test", "path": path, "value": c["image"]},
           {"op": "replace", "path": path, "value": image}]
    c["image"] = image
    args = ("patch", "deployment", NAME, "--type=json", "-p", json.dumps(ops))
    require(kube(*args, "--dry-run=server")["spec"] == spec, "unexpected dry-run change")
    try:
        result = kube(*args)
    except (subprocess.SubprocessError, json.JSONDecodeError):
        result = read()
        if (result["metadata"]["uid"] != state["metadata"]["uid"]
                or result["metadata"]["generation"] != state["metadata"]["generation"] + 1
                or result["spec"] != spec):
            raise
    return result, spec


def wait_for(state, spec, digest):
    require(state["spec"] == spec, "unexpected rollout change")
    subprocess.run(["kubectl", "--context", "verdantflare", "-n", "verdantflare",
                    "rollout", "status", "deployment/" + NAME, "--timeout=5m"], check=True, timeout=320)
    live = read()
    require(live["metadata"]["uid"] == state["metadata"]["uid"]
            and live["metadata"]["generation"] == state["metadata"]["generation"]
            and live["spec"] == spec, "concurrent rollout")
    verify(live, digest)


def rollout(previous, previous_digest, target, digest):
    for tag, value in ((previous, previous_digest), (target, digest)):
        require(re.fullmatch(r"service-control-v[0-9]+\.[0-9]+\.[0-9]+", tag)
                and re.fullmatch(r"sha256:[0-9a-f]{64}", value), "invalid image identity")
    require(previous != target and digest != previous_digest, "unchanged image")
    before = read()
    _, c = container(before["spec"])
    old = c["image"]
    require(old in (REPO + ":" + previous, REPO + ":" + previous + "@" + previous_digest),
            "unexpected baseline")
    require(c["readinessProbe"]["httpGet"]["path"] == "/readyz/catalog-update-enforced"
            and any(e["name"] == "CONTROL_CATALOG_UPDATE_ENFORCE" and e.get("value") == "true"
                    for e in c["env"]), "missing catalog enforcement")
    verify(before, previous_digest)
    changed, expected = patch(before, REPO + ":" + target + "@" + digest)
    try:
        wait_for(changed, expected, digest)
    except Exception:
        live = read()
        require(live["metadata"]["uid"] == before["metadata"]["uid"]
                and live["metadata"]["generation"] == changed["metadata"]["generation"]
                and live["spec"] == expected, "rollout no longer owned, refusing rollback")
        restored, spec = patch(live, old)
        wait_for(restored, spec, previous_digest)
        raise


if __name__ == "__main__":
    rollout(*sys.argv[1:])
