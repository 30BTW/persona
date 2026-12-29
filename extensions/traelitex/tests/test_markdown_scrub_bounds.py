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
            ("angle_opens", ")" + "[a](<" * 8000),
            ("close_parens", "](" * 40000),
            ("title_quotes", ")" + '[a](x "' * 5000),
            ("title_closed", ")" + '[a](x "' * 5000 + ")"),
            ("bracket_normal", ")" + "[a](x[" * 8000),
            ("bracket_angle", ")" + "[a](<[" * 8000),
            ("paren_bracket", ")" + "[a](x[)" * 8000),
            ("angle_bracket", ")" + "[a](<[>" * 8000),
            ("unclosed_parens", "[a](x" + ")" * 100000),
            ("unclosed_angle_gt", "[a](<x" + ">" * 100000),
            ("unclosed_bracket_many", "[a](//cdn.example/a?sign=S" + "[b" * 5000 + ") "),
            ("unclosed_bracket_angle_many", "[a](<//cdn.example/a?sign=S" + "[b" * 5000 + ">) "),
            ("bare_brackets", "http://a[" * 10000),
            ("many_bracket_groups", "[a](https://x.example/" + "[1]" * 20000 + "?sign=S)"),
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

    def test_many_bracket_groups_and_angle_targets_are_scrubbed(self):
        groups = "&".join("p[%d]=%d" % (i, i) for i in range(12))
        url = "https://x.example/path?" + groups + "&sign=SECRET"
        link = "[链接](%s)" % url
        image = "![图](%s)" % url
        angle_link = "[链接](<%s>)" % url
        angle_image = "![图](<%s>)" % url
        self.assertEqual(norm.scrub_text(link), "链接")
        self.assertEqual(norm.scrub_text(image), "[图片：图]")
        self.assertEqual(norm.scrub_text(angle_link), "链接")
        self.assertEqual(norm.scrub_text(angle_image), "[图片：图]")
        self.assertEqual(norm._markdown_image_dests(image), [url])
        self.assertEqual(norm._markdown_image_dests(angle_image), [url])

    def test_unclosed_brackets_in_markdown_and_title_are_scrubbed(self):
        for text in ("[链接](https://x.example/a?p[0=1&sign=SECRET)",
                     "[链接](<https://x.example/a?p[0=1&sign=SECRET>)",
                     "![图](https://x.example/a?p[0=1&sign=SECRET)"):
            out = norm.scrub_text(text)
            self.assertNotIn("SECRET", out)
            self.assertNotIn("sign=", out)
        self.assertEqual(norm.scrub_text('[x](https://x.example/a "title [ sign=SECRET")'),
                         "[x](https://x.example/a)")
        self.assertEqual(norm.scrub_text("[x](https://x.example/a 'title [')"), "[x](https://x.example/a)")
        self.assertEqual(norm.scrub_text("[a](<x [b](y) z> q)"), "[a](<x b z> q)")

    def test_at_owner_and_legal_links_are_preserved(self):
        self.assertEqual(norm.scrub_text("[主人](at://owner) 请确认"), "[主人](at://owner) 请确认")
        self.assertEqual(norm.scrub_text("[主人](<at://owner>) 请确认"), "[主人](<at://owner>) 请确认")
        self.assertEqual(norm.scrub_text("[普通](https://example.com/project/1?x=1)"),
                         "[普通](https://example.com/project/1?x=1)")

    def test_bare_urls_with_brackets_fail_closed_and_keep_annotations(self):
        for text in (
            "https://x.example/p[0]=1&sign=SECRET",
            "https://x.example/p[0=1&sign=SECRET",
            "https://x.example/p[0]=0&p[1]=1&p[2]=2&p[3]=3&p[4]=4&p[5]=5&p[6]=6&p[7]=7&p[8]=8&sign=SECRET",
            "https://x.example/a]&sign=SECRET",
            "http://[0=1&sign=SECRET",
            "http://[::1]/x?sign=SECRET",
        ):
            out = norm.scrub_text(text)
            self.assertNotIn("SECRET", out)
            self.assertNotIn("sign=", out)
            self.assertIn("[链接已移除]", out)
        self.assertEqual(norm.scrub_text("[https://example.com]"), "[https://example.com]")
        self.assertEqual(norm.scrub_text("https://example.com[注]"), "https://example.com[注]")
        self.assertEqual(norm.scrub_text("https://x.example/a[0]=1"), "https://x.example/a[0]=1")
        self.assertEqual(norm.scrub_text("http://[::1]:8080/x"), "http://[::1]:8080/x")
        self.assertEqual(norm.scrub_text("https://x.example/a?sign=S[文档](https://y.example/b)"),
                         "[链接已移除][文档](https://y.example/b)")
        self.assertEqual(norm.scrub_text("https://x.example/a[文档](https://y.example/b)"),
                         "https://x.example/a[文档](https://y.example/b)")

    def test_bare_url_bracket_tails_with_sensitive_params_are_scrubbed(self):
        token_out = norm.scrub_text("https://cdn.example/f?x=1&a[0]=1&token=SECRET")
        self.assertNotIn("SECRET", token_out)
        self.assertNotIn("token=", token_out)
        self.assertIn("https://cdn.example/f?x=1", token_out)
        sig_out = norm.scrub_text("https://cdn.example/f?x=1[0=1&signature=SECRET")
        self.assertNotIn("SECRET", sig_out)
        self.assertNotIn("signature=", sig_out)
        self.assertIn("https://cdn.example/f?x=1", sig_out)
        residue_out = norm.scrub_text("https://cdn.example/f?sign=1&a[0]=SECRET")
        self.assertNotIn("SECRET", residue_out)
        self.assertNotIn("sign=", residue_out)
        self.assertIn("[链接已移除]", residue_out)
        for text in ("https://cdn.example/f?x=1[token=SECRET",
                     "https://cdn.example/f?x=1[signature=SECRET",
                     "https://cdn.example/f?token=1&a[0]=SECRET",
                     "https://cdn.example/f[token=SECRET"):
            out = norm.scrub_text(text)
            self.assertNotIn("SECRET", out)
            self.assertIn("[链接已移除]", out)

    def test_bracket_groups_inside_destinations_do_not_end_links_early(self):
        link = norm.scrub_text("[x](https://example.com/a?p[)=1]&sign=SECRET)")
        self.assertEqual(link, "x")
        self.assertNotIn("SECRET", link)
        self.assertNotIn("sign=", link)
        image = norm.scrub_text("![img](https://example.com/a?p[)=1]&token=SECRET)")
        self.assertEqual(image, "[图片：img]")
        self.assertNotIn("SECRET", image)
        self.assertNotIn("token=", image)
        angle = norm.scrub_text("[x](<https://example.com/a?p[>=1]&sign=SECRET>)")
        self.assertEqual(angle, "x")
        self.assertNotIn("SECRET", angle)
        self.assertNotIn("sign=", angle)
        legal = norm.scrub_text("[x](https://example.com/a?p[)=1]&a[0]=1&x=ok)")
        self.assertIn("[x](https://example.com/a?", legal)
        self.assertIn("x=ok)", legal)
        for text in ("[x](https://example.com/a?p[)=1&sign=SECRET)",
                     "[x](<https://example.com/a?p[>=1&sign=SECRET>)",
                     "https://example.com/a?p[)=1&sign=SECRET)"):
            out = norm.scrub_text(text)
            self.assertNotIn("SECRET", out)
            self.assertNotIn("sign=", out)

    def test_bare_ipv6_urls_keep_harmless_queries_and_scrub_sensitive_ones(self):
        self.assertEqual(norm.scrub_text("http://[::1]:8080/x?w=1"), "http://[::1]:8080/x?w=1")
        self.assertEqual(norm.scrub_text("http://[::1]:8080/x?token=SECRET"), "http://[::1]:8080/x")
        out = norm.scrub_text("http://[::1]:8080/x?sign=1&a[0]=SECRET")
        self.assertNotIn("SECRET", out)
        self.assertNotIn("sign=", out)
        self.assertIn("[链接已移除]", out)

    def test_unclosed_bracket_non_http_targets_are_scrubbed(self):
        self.assertEqual(norm.scrub_text("[x](//cdn.example/a?sign=SECRET[b)"), "x")
        self.assertEqual(norm.scrub_text("[x](ftp://host/a?token=SECRET[b)"), "x")
        self.assertEqual(norm.scrub_text("[x](<//cdn.example/a?sign=SECRET[b>)"), "x")
        self.assertEqual(norm.scrub_text("[x](//cdn.example/a?sign=SECRET[b) safe tail"), "x safe tail")
        for text in ("[x](//cdn.example/a?sign=SECRET[b)",
                     "[x](ftp://host/a?token=SECRET[b)",
                     "[x](<//cdn.example/a?sign=SECRET[b>)",
                     "[x](//cdn.example/a?sign=SECRET[b) safe tail",
                     "[x](mailto:a@example.com?sign=SECRET[b)"):
            out = norm.scrub_text(text)
            self.assertNotIn("SECRET", out)
            self.assertNotIn("sign=", out)
            self.assertNotIn("token=", out)


if __name__ == "__main__":
    unittest.main()
