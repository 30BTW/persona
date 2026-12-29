import { test } from "node:test";
import assert from "node:assert/strict";
import en from "../src/locales/en.json";
import zh from "../src/locales/zh-Hans.json";
import ja from "../src/locales/ja.json";
import { fmt, textsFor } from "../src/i18n.ts";
const tables: Record<"en" | "zh-Hans" | "ja", Record<string, string>> = { en: en as Record<string, string>, "zh-Hans": zh as Record<string, string>, ja: ja as Record<string, string> };
const locales = ["en", "zh-Hans", "ja"] as const;
const placeholders = (text: string) => [...text.matchAll(/\{(\w+)\}/g)].map(match => match[1]).sort();
const newKeys = ["libraryFilterLabel", "libraryFilterHint", "libraryFilterAction", "libraryClearAction", "libraryMatchCount", "libraryNoMatches", "opmlShow", "opmlHide", "opmlExport", "opmlTitle", "opmlHint", "opmlCount", "opmlSkipped", "opmlTruncated", "toolSubscriptions", "subQuery", "subGenre", "subLimit", "subEmpty", "subNoMatches", "subTotal", "subMatched", "subShowing"];
test("all three locale files carry the same non-empty keys and placeholders", () => {
  const keys = Object.keys(tables.en).sort();
  for (const locale of locales) {
    assert.deepEqual(Object.keys(tables[locale]).sort(), keys, locale);
    for (const key of keys) {
      assert.equal(typeof tables[locale][key], "string", `${locale}.${key}`);
      assert.ok(tables[locale][key].length > 0, `${locale}.${key}`);
      assert.deepEqual(placeholders(tables[locale][key]), placeholders(tables.en[key]), `${locale}.${key}`);
    }
  }
  for (const key of newKeys) {
    assert.ok(key in tables.en && key in tables["zh-Hans"] && key in tables.ja, key);
  }
});
test("Japanese copy never puts a space between Japanese text and English or numbers", () => {
  const JA = "\\u3040-\\u30ff\\u3400-\\u4dbf\\u4e00-\\u9fff\\u3005\\u3006";
  const bad = new RegExp(`(?:[${JA}]\\s+[A-Za-z0-9]|[A-Za-z0-9]\\s+[${JA}])`, "u");
  for (const [key, value] of Object.entries(tables.ja)) {
    const normalized = value.replace(/\{[A-Za-z_][A-Za-z0-9_]*\}/g, "0");
    assert.equal(bad.test(normalized), false, `ja.${key}: ${JSON.stringify(value)}`);
  }
  assert.ok(tables.ja.opmlShow.includes("OPMLを"));
  assert.ok(tables.ja.opmlSkipped.includes("RSSリンク"));
  assert.ok(tables.ja.subTotal.includes("{total}件"));
  assert.ok(tables.ja.subQuery.includes("120文字"));
});
test("locale selection and placeholder formatting cover all three languages", () => {
  assert.equal(textsFor("ja-JP").discover, tables.ja.discover);
  assert.equal(textsFor("zh-Hans").discover, tables["zh-Hans"].discover);
  assert.equal(textsFor("fr").discover, tables.en.discover);
  assert.equal(fmt(tables["zh-Hans"].libraryMatchCount, { matched: 2, total: 5 }), "匹配 2 / 共 5 档");
  assert.equal(fmt(tables.ja.opmlSkipped, { count: 3 }), "RSSリンクがない3件の番組は含まれていません。");
  assert.equal(fmt(tables.en.opmlCount, { included: 1, total: 2 }), "Included 1 of 2 shows.");
  assert.equal(fmt(tables.ja.libraryMatchCount, { matched: 1, total: 4 }), "4件中1件が一致");
});
