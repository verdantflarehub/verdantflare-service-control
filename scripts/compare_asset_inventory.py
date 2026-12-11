"""Compare metadata-only server-side inventories without downloading media.

The input contains complete byte digests computed inside PostgreSQL. Known
pre-existing empty-video records are preserved and reported, never called playable.
"""
import argparse
import json
from pathlib import Path


def compare(before, after, allow_revisions=False):
    old = {r["resource_id"]: r for r in before["resources"]}
    current = {r["resource_id"]: r for r in after["resources"]}
    concurrent = set()
    known_missing = []
    for snapshot in (before, after):
        for row in snapshot["resources"]:
            if row["cover_digest_matches"] is not True or row["video_digest_matches"] is not True:
                raise ValueError("Resource byte digest mismatch: " + row["resource_id"])
        for row in snapshot["items"]:
            if row["digest_matches"] is not True:
                raise ValueError("Item byte digest mismatch: " + row["item_id"])
    for rid, row in current.items():
        if row["status"] == "active" and row["media_type"] == "video" and not row["video_bytes"]:
            if old.get(rid) != row:
                raise ValueError("New or changed active video has no video bytes: " + rid)
            known_missing.append(rid)
    for rid, row in old.items():
        fresh = current.get(rid)
        if row["media_type"] == "video" and row["status"] == "active" and not row["video_bytes"]:
            fields = ("video_bytes", "video_sha256", "status", "revision")
            if fresh is None or any(row[key] != fresh[key] for key in fields):
                raise ValueError("Previously missing video requires individual reconciliation: " + rid)
        if fresh != row:
            if not (allow_revisions and fresh and fresh["revision"] > row["revision"]
                    and fresh["organization_id"] == row["organization_id"]
                    and fresh["media_type"] == row["media_type"]
                    and fresh["updated_at"] >= row["updated_at"]):
                raise ValueError("Existing resource changed without a business revision: " + rid)
            concurrent.add(rid)
    items = {r["item_id"]: r for r in after["items"]}
    for row in before["items"]:
        if items.get(row["item_id"]) != row:
            if not (allow_revisions and row["resource_id"] in concurrent):
                raise ValueError("Existing item changed without a parent revision: " + row["item_id"])
    return {"preservedResources": len(old), "preservedItems": len(before["items"]),
            "concurrentBusinessChanges": len(concurrent), "preExistingMissingVideos": known_missing,
            "newResources": sorted(current.keys() - old.keys()),
            "knowledgeWithoutMediaDigest": sorted(rid for rid, row in current.items()
                if row["media_type"] == "knowledge" and not row["image_sha256"] and not row["video_sha256"])}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before")
    parser.add_argument("after")
    parser.add_argument("--allow-revisions", action="store_true")
    args = parser.parse_args()
    print(json.dumps(compare(json.loads(Path(args.before).read_text()),
                             json.loads(Path(args.after).read_text()), args.allow_revisions), sort_keys=True))
