import copy
import unittest
from compare_asset_inventory import compare


def fixture():
    return {"resources": [{"resource_id": "r1", "organization_id": "official", "media_type": "image", "status": "active", "revision": 1, "updated_at": "2026-12-01T00:00:00Z", "image_sha256": "a", "video_sha256": "", "cover_bytes": 100, "video_bytes": 0, "cover_digest_matches": True, "video_digest_matches": True}], "items": [{"item_id": "i1", "resource_id": "r1", "image_sha256": "a", "size_bytes": 100, "digest_matches": True}]}


class PreservationTest(unittest.TestCase):
    def test_unchanged(self):
        self.assertEqual(compare(fixture(), fixture())["concurrentBusinessChanges"], 0)

    def test_valid_append(self):
        before = fixture(); after = copy.deepcopy(before)
        after["resources"].append(dict(after["resources"][0], resource_id="r2"))
        compare(before, after)

    def test_bad_digest_rejected_before_and_after(self):
        before = fixture(); before["resources"][0]["cover_digest_matches"] = False
        with self.assertRaises(ValueError): compare(before, copy.deepcopy(before))
        before = fixture(); after = copy.deepcopy(before); after["items"].append(dict(after["items"][0], item_id="i2", digest_matches=False))
        with self.assertRaises(ValueError): compare(before, after, True)

    def test_concurrent_revision_preserves_assistant_operation(self):
        before = fixture(); after = copy.deepcopy(before); after["resources"][0].update(revision=2, status="withdrawn", updated_at="2026-12-02T00:00:00Z"); after["items"] = []
        self.assertEqual(compare(before, after, True)["concurrentBusinessChanges"], 1)
        with self.assertRaises(ValueError): compare(before, after)

    def test_silent_byte_change_rejected(self):
        before = fixture(); after = copy.deepcopy(before); after["resources"][0]["image_sha256"] = "b"
        with self.assertRaises(ValueError): compare(before, after, True)

    def test_new_missing_video_rejected_existing_reported(self):
        before = fixture(); after = copy.deepcopy(before); after["resources"][0]["media_type"] = "video"
        with self.assertRaises(ValueError): compare(before, after, True)
        self.assertEqual(compare(after, after)["preExistingMissingVideos"], ["r1"])

    def test_revision_cannot_move_organization(self):
        before = fixture(); after = copy.deepcopy(before); after["resources"][0].update(revision=2, organization_id="other")
        with self.assertRaises(ValueError): compare(before, after, True)


if __name__ == "__main__": unittest.main()
