"""Markdown scrubbing stays bounded on hostile bracket and tag floods and keeps normal Chinese links."""
import time
import unittest

import helpers  # noqa: F401
from traelite_persona import normalizer as norm


class MarkdownScrubBoundsTest(unittest.TestCase):
    def test_hostile_bracket_and_tag_floods_finish_quickly(self):
        cases = (
            ("open_brackets", "[" * 40000),
            ("link_opens", "[a](" * 6000),
            ("html_images", "<img" * 40000),
            ("open_tags", "<" * 600000),
            ("md_images", "![" * 25000),
            ("link_after_close", ")" + "[a](" * 8000),
            ("image_after_close", ")" + "![a](" * 8000),
            ("label_no_close", ")" + "[" * 40000 + "](" + "x"),
            ("tag_far_close", "<" * 600000 + ">"),
        )
        for name, text in cases:
            with self.subTest(case=name):
                started = time.monotonic()
                out = norm.scrub_text(text)
                elapsed = time.monotonic() - started
                self.assertIsInstance(out, str)
                self.assertLess(elapsed, 1.0, "%s took %.2fs" % (name, elapsed))

    def test_legal_chinese_links_and_images_keep_their_scrubbed_form(self):
        text = ("看 [文档](https://lite.trae.cn/project/1?w=2) 和 "
                "[签名](https://lite.trae.cn/x?sign=SECRET) 和 "
                "[v6](http://[::1]:8080/x?sign=S4) 和 "
                "![截图](https://cdn.example.invalid/a.png?q=[1]&sign=S2) 以及 "
                "<img src=\"https://cdn.example.invalid/b.png?sign=S3\" alt=\"图<3\"> 正常中文")
        out = norm.scrub_text(text)
        self.assertIn("[文档](https://lite.trae.cn/project/1?w=2)", out)
        self.assertIn("签名", out)
        self.assertEqual(norm.scrub_text("[v6](http://[::1]:8080/x?sign=S4)"), "v6")
        self.assertEqual(norm.scrub_text("listen on http://[::1]:8080/x"), "listen on http://[::1]:8080/x")
        self.assertIn("[图片：截图]", out)
        self.assertIn("[图片：图<3]", out)
        self.assertIn("正常中文", out)
        for secret in ("SECRET", "S4", "S2", "S3"):
            self.assertNotIn(secret, out)
        many_brackets = norm.scrub_text("![图](https://cdn.example.invalid/x.png?q=[1][2][3]&sign=S5)")
        self.assertIn("[图片：图]", many_brackets)
        self.assertNotIn("S5", many_brackets)
        bare = norm.scrub_text("https://x.example/a?sign=S[文档](https://y.example/b)")
        self.assertNotIn("sign=S", bare)
        self.assertIn("[文档](https://y.example/b)", bare)
        dotted = norm.scrub_text("İİİİİ <img src=\"https://x.example/a?sign=SECRET\" alt=\"图\">")
        self.assertIn("[图片：图]", dotted)
        self.assertNotIn("SECRET", dotted)
        self.assertNotIn("src=", dotted)
        long_label = "长" * 800
        long_alt = "图" * 600
        long_text = norm.scrub_text("[%s](https://lite.trae.cn/x?w=1) ![%s](https://cdn.example.invalid/c.png)"
                                    % (long_label, long_alt))
        self.assertIn("[%s](https://lite.trae.cn/x?w=1)" % long_label, long_text)
        self.assertIn("[图片：图图图图", long_text)
        self.assertNotIn("![", long_text)


if __name__ == "__main__":
    unittest.main()
