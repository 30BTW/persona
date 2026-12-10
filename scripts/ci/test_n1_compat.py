import sys
from pathlib import Path
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import n1_compat  # noqa: E402


class ChoosePreviousTests(unittest.TestCase):
    def test_newest_stable_tag_not_at_head(self):
        tags = [("v0.15.0", "head"), ("v0.14.0", "old"), ("v0.13.0", "older")]
        self.assertEqual("v0.14.0", n1_compat.choose_previous(tags, "head"))

    def test_prerelease_tags_are_skipped(self):
        self.assertEqual("v0.13.0", n1_compat.choose_previous([("v0.14.0-beta.1", "x"), ("v0.13.0", "y")], "head"))

    def test_no_previous_release(self):
        self.assertIsNone(n1_compat.choose_previous([("v0.13.0-beta.5", "head")], "head"))


if __name__ == "__main__":
    unittest.main()
