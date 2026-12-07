import en from "../src/i18n/locales/en/public-share.json";
import zh from "../src/i18n/locales/zh-Hans/public-share.json";
import ja from "../src/i18n/locales/ja/public-share.json";

export type PublicLang = "en" | "ja" | "zh-Hans";

type Catalog = Record<string, string>;

const CATALOGS: Record<PublicLang, Catalog> = {
  en,
  ja,
  "zh-Hans": zh,
};

type PluralBase<K extends string> = K extends `${infer Base}_one` | `${infer Base}_other` ? Base : K;
export type PublicShareKey = `public-share.${PluralBase<keyof typeof en & string>}`;
export type Translator = (key: PublicShareKey, vars?: Record<string, string | number>) => string;

/** Picks the first preferred browser language supported by the public viewer among en, ja, and zh-Hans (fallback en). */
export function resolveLanguage(languages?: readonly string[] | null): PublicLang {
  const list = languages && languages.length > 0 ? languages : [];
  for (const raw of list) {
    if (!raw || typeof raw !== "string") continue;
    const primary = raw.trim().toLowerCase().split(/[-_]/)[0];
    if (primary === "zh") return "zh-Hans";
    if (primary === "ja") return "ja";
    if (primary === "en") return "en";
  }
  return "en";
}

export function createTranslator(lang: PublicLang): Translator {
  const catalog = CATALOGS[lang] ?? CATALOGS.en;
  return (key, vars) => {
    const rawKey = key.startsWith("public-share.") ? key.slice("public-share.".length) : key;
    let template: string | undefined;
    if (vars && typeof vars.count === "number") {
      if (lang === "en" && vars.count === 1 && Object.hasOwn(catalog, `${rawKey}_one`)) {
        template = catalog[`${rawKey}_one`];
      } else if (Object.hasOwn(catalog, `${rawKey}_other`)) {
        template = catalog[`${rawKey}_other`];
      }
    }
    if (template === undefined) {
      template = catalog[rawKey] ?? CATALOGS.en[rawKey] ?? rawKey;
    }
    if (!vars) return template;
    return template.replace(/\{(\w+)\}/g, (match, name: string) => (Object.hasOwn(vars, name) ? String(vars[name]) : match));
  };
}
