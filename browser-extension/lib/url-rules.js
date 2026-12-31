// URL rules deciding whether the in-page "Ask Persona" selection button may appear.
//
// This file intentionally has no ESM `export` statements: it is loaded both as a classic
// content script (manifest content_scripts, before content.js) and imported for its
// globalThis side effect by node:test. background/popup read/write the raw strings and do
// not need the matcher. Keeping one implementation here avoids content.js drifting from
// the unit-tested rules in a no-build extension.
(function installPersonaUrlRules(root) {
  const MODE_BLACKLIST = "blacklist";
  const MODE_WHITELIST = "whitelist";

  function normalizeMode(mode) {
    return mode === MODE_WHITELIST ? MODE_WHITELIST : MODE_BLACKLIST;
  }

  // Splits the textarea value (one rule per line) or a string array into trimmed,
  // non-empty rules. An array is used as given; a string is split on line breaks.
  function parseRules(raw) {
    if (Array.isArray(raw)) {
      return raw.map((r) => String(r ?? "").trim()).filter(Boolean);
    }
    return String(raw ?? "")
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
  }

  function tryHttpUrl(raw) {
    try {
      const u = new URL(raw);
      return u.protocol === "http:" || u.protocol === "https:" ? u : null;
    } catch {
      return null;
    }
  }

  function withoutHash(u) {
    return `${u.origin}${u.pathname}${u.search}`;
  }

  const UNICODE_DOTS = /[\u3002\uff0e\uff61]/g;
  const FORBIDDEN_HOST_CHARS = /[\s\x00-\x1f\x7f-\x9f/\\?#@<>^|]/;

  function hasValidHostChars(host, bracketed) {
    if (!host) return false;
    if (FORBIDDEN_HOST_CHARS.test(host)) return false;
    if (!bracketed && /[:[\]]/.test(host)) return false;
    return true;
  }

  // Splits host[:port] into its host token and canonical port. Malformed
  // authorities (unclosed brackets, empty/non-numeric/out-of-range ports) return
  // null so the rule fails closed instead of compiling a bogus matcher.
  function splitHostPort(hostPort) {
    let host;
    let portText = null;
    if (hostPort.startsWith("[")) {
      const close = hostPort.indexOf("]");
      if (close < 0) return null;
      host = hostPort.slice(0, close + 1);
      const rest = hostPort.slice(close + 1);
      if (rest !== "") {
        if (!rest.startsWith(":")) return null;
        portText = rest.slice(1);
      }
    } else {
      const colon = hostPort.indexOf(":");
      if (colon < 0) {
        host = hostPort;
      } else {
        host = hostPort.slice(0, colon);
        portText = hostPort.slice(colon + 1);
      }
    }
    if (!host) return null;
    if (portText === null) return { host, port: "" };
    if (portText === "*") return { host, port: ":*" };
    if (!/^\d+$/.test(portText)) return null;
    const portNumber = Number(portText);
    if (!Number.isFinite(portNumber) || portNumber > 65535) return null;
    return { host, port: `:${portNumber}` };
  }

  // Parses one host token through the WHATWG URL parser and checks the parser
  // consumed the whole token as the hostname: no credentials, path, query or hash
  // may leak in ("\" would become a path separator and "@" userinfo). Returns the
  // canonical hostname, or null so malformed hosts fail closed.
  function parseHostThroughUrl(hostToken, bracketed) {
    let parsed;
    try {
      parsed = new URL(`http://${hostToken}`);
    } catch {
      return null;
    }
    if (parsed.username || parsed.password || parsed.pathname !== "/" || parsed.search || parsed.hash) {
      return null;
    }
    const hostname = parsed.hostname;
    if (!hostname) return null;
    if (bracketed) {
      if (!hostname.startsWith("[") || !hostname.endsWith("]")) return null;
    } else if (hostname.includes("[") || hostname.includes("]") || hostname.includes(":")) {
      return null;
    }
    return hostname;
  }

  // Normalizes one rule host token to browser URL hostname form (IDN punycode,
  // canonical IPv4, lowercase). Returns null for malformed hosts instead of
  // falling back to raw input.
  function normalizeHost(host) {
    if (!host) return null;
    if (host.startsWith("[") || host.includes("[") || host.includes("]")) {
      if (!host.startsWith("[") || !host.endsWith("]")) return null;
      const inner = host.slice(1, -1);
      if (!inner || !hasValidHostChars(host, true)) return null;
      if (inner.includes("*")) {
        if (!/^[0-9a-fA-F:.*]+$/.test(inner) || !inner.includes(":")) return null;
        return host.toLowerCase();
      }
      return parseHostThroughUrl(host, true);
    }
    if (host.includes("*")) {
      if (!hasValidHostChars(host, false)) return null;
      const labels = host.replace(UNICODE_DOTS, ".").split(".");
      const hostParts = [];
      for (const label of labels) {
        if (!label) {
          hostParts.push(label);
        } else if (label.includes("*")) {
          // A label mixing a wildcard with non-ASCII text cannot be punycoded as a
          // whole; reject it instead of keeping bytes that can never match.
          if (/[^\x00-\x7f]/.test(label) || !/^[a-zA-Z0-9_*-]+$/.test(label)) return null;
          hostParts.push(label);
        } else if (!/[^\x00-\x7f]/.test(label)) {
          if (!/^[a-zA-Z0-9_-]+$/.test(label)) return null;
          hostParts.push(label);
        } else {
          const normalized = parseHostThroughUrl(label, false);
          if (!normalized || normalized.includes(".") || normalized.includes("[") || normalized.includes(":")) {
            return null;
          }
          hostParts.push(normalized);
        }
      }
      return hostParts.join(".");
    }
    if (!hasValidHostChars(host, false)) return null;
    return parseHostThroughUrl(host.replace(UNICODE_DOTS, "."), false);
  }

  function encodeUrlChars(text, extraChars) {
    let out = "";
    for (const ch of text) {
      const cp = ch.codePointAt(0);
      if (cp <= 0x1f || cp >= 0x7f || extraChars.includes(ch)) {
        if (ch === "'") {
          out += "%27";
        } else {
          try {
            out += encodeURIComponent(ch);
          } catch {
            out += "%EF%BF%BD";
          }
        }
      } else {
        out += ch;
      }
    }
    return out;
  }

  function normalizePathPart(pathPart) {
    const queryAt = pathPart.indexOf("?");
    const rawPath = queryAt >= 0 ? pathPart.slice(0, queryAt) : pathPart;
    const rawQuery = queryAt >= 0 ? pathPart.slice(queryAt) : "";
    return encodeUrlChars(rawPath, ' "<>`{}') + (rawQuery ? encodeUrlChars(rawQuery, ' "<>\'') : "");
  }

  // Linear-time glob match: "*" matches any run of characters (including none) and
  // every other character is literal; callers fold case beforehand. Splitting on
  // "*" and scanning each remaining piece forward never backtracks, so repeated or
  // interleaved wildcards cannot trigger exponential RegExp backtracking.
  function globMatch(pattern, target) {
    if (!pattern.includes("*")) return pattern === target;
    const parts = pattern.split("*");
    const first = parts[0];
    if (!target.startsWith(first)) return false;
    const last = parts[parts.length - 1];
    let pos = first.length;
    const endLimit = target.length - last.length;
    if (endLimit < pos) return false;
    for (let i = 1; i < parts.length - 1; i++) {
      const part = parts[i];
      if (!part) continue;
      const at = target.indexOf(part, pos);
      if (at < 0 || at + part.length > endLimit) return false;
      pos = at + part.length;
    }
    return target.endsWith(last);
  }

  // Compiles one rule into a structured matcher tested against the normalized URL
  // (always http/https, trailing "/" present, credentials and hash removed). Returns
  // null when empty or malformed. Matching is linear-time and zero-backtracking
  // instead of a RegExp so untrusted rule lists cannot trigger ReDoS.
  //
  // Accepted forms ("*" is the only wildcard):
  //   example.com                 host itself + every subdomain, any port/path
  //   *.example.com               any matching host (here: subdomains), any path
  //   example.com/news/*          host exactly example.com, path glob
  //   *shop*.example.com/p?x=*   wildcards in host, path and query
  //   https://example.com/x       explicit scheme (http:// or https://)
  function compileRule(ruleRaw) {
    let rule = String(ruleRaw ?? "").trim();
    const hashAt = rule.indexOf("#");
    if (hashAt >= 0) rule = rule.slice(0, hashAt).trim();
    if (!rule) return null;

    let schemes = ["http", "https"];
    const schemeMatch = /^([a-z][a-z0-9+.-]*|\*):\/\//i.exec(rule);
    if (schemeMatch) {
      const scheme = schemeMatch[1].toLowerCase();
      if (scheme === "*") schemes = ["http", "https"];
      else if (scheme === "http") schemes = ["http"];
      else if (scheme === "https") schemes = ["https"];
      else return null; // unsupported scheme rule (chrome://, about:, ...): ignore it
      rule = rule.slice(schemeMatch[0].length);
    }

    const slash = rule.indexOf("/");
    const query = rule.indexOf("?");
    const sep = slash >= 0 && (query < 0 || slash < query) ? slash : query;
    const hostPort = sep === -1 ? rule : rule.slice(0, sep);
    let pathPart = sep === -1 ? "" : rule.slice(sep);
    if (pathPart.startsWith("?")) pathPart = `/${pathPart}`;
    if (!hostPort) return null;

    const split = splitHostPort(hostPort);
    if (!split) return null;
    const normalizedHost = normalizeHost(split.host);
    if (!normalizedHost) return null;
    const hostPattern = normalizedHost.toLowerCase();
    const port = split.port;

    // Wildcards in the HOST must never cross a path separator or port delimiter:
    // the structured matcher compares host tokens directly, so a wildcard can
    // never swallow a port suffix or a path segment.
    const isBracketedIpv6 = hostPattern.startsWith("[") && hostPattern.endsWith("]");
    const hostHasWildcard = hostPattern.includes("*");
    const isIpv4Host = !hostHasWildcard && !isBracketedIpv6 && /^\d{1,3}(?:\.\d{1,3}){3}$/.test(hostPattern);
    // A bare name without wildcards ("example.com") covers the host itself and every
    // subdomain ("www.example.com", "a.b.example.com") but not "evilexample.com":
    // the optional prefix must end in a dot. IPv4 literals match exactly only.
    const matchesSubdomains = sep === -1 && !hostHasWildcard && !isBracketedIpv6 && !isIpv4Host;

    // Port: absent or ":*" accepts any port; otherwise match the URL's effective
    // port (explicit port, or the scheme default because browser URLs omit it).
    let requiredPort = null;
    if (port && port !== ":*") requiredPort = port.slice(1);

    let pathPattern = null;
    if (sep !== -1) pathPattern = normalizePathPart(pathPart).toLowerCase();

    function hostMatches(targetHost) {
      if (isBracketedIpv6) {
        if (!targetHost.startsWith("[") || !targetHost.endsWith("]")) return false;
        return hostHasWildcard ? globMatch(hostPattern, targetHost) : targetHost === hostPattern;
      }
      if (targetHost.startsWith("[") || targetHost.includes(":")) return false;
      if (hostHasWildcard) return globMatch(hostPattern, targetHost);
      if (targetHost === hostPattern) return true;
      if (!matchesSubdomains || !targetHost.endsWith(`.${hostPattern}`)) return false;
      const prefix = targetHost.slice(0, targetHost.length - hostPattern.length - 1);
      return /^[a-z0-9-]+(?:\.[a-z0-9-]+)*$/.test(prefix);
    }

    return {
      test(target) {
        const text = String(target ?? "");
        const schemeEnd = text.indexOf("://");
        if (schemeEnd < 0) return false;
        const scheme = text.slice(0, schemeEnd).toLowerCase();
        if (!schemes.includes(scheme)) return false;
        const rest = text.slice(schemeEnd + 3);
        let pathAt = rest.length;
        for (let i = 0; i < rest.length; i++) {
          const code = rest.charCodeAt(i);
          if (code === 47 || code === 63) {
            // "/" or "?"
            pathAt = i;
            break;
          }
        }
        const authority = rest.slice(0, pathAt);
        const path = rest.slice(pathAt);
        let targetHost;
        let targetPort = "";
        if (authority.startsWith("[")) {
          const close = authority.indexOf("]");
          if (close < 0) return false;
          targetHost = authority.slice(0, close + 1).toLowerCase();
          const after = authority.slice(close + 1);
          if (after !== "") {
            if (!after.startsWith(":")) return false;
            targetPort = after.slice(1);
            if (!/^\d+$/.test(targetPort)) return false;
          }
        } else {
          const colon = authority.indexOf(":");
          if (colon < 0) {
            targetHost = authority.toLowerCase();
          } else {
            targetHost = authority.slice(0, colon).toLowerCase();
            targetPort = authority.slice(colon + 1);
            if (!/^\d+$/.test(targetPort)) return false;
          }
        }
        targetPort = targetPort.replace(/^0+(?=\d)/, "");
        if (requiredPort !== null) {
          const effectivePort = targetPort || (scheme === "https" ? "443" : "80");
          if (effectivePort !== requiredPort) return false;
        }
        if (!hostMatches(targetHost)) return false;
        if (pathPattern === null) return path === "" || path.startsWith("/") || path.startsWith("?");
        return globMatch(pathPattern, path.toLowerCase());
      },
    };
  }

  function urlMatchesRule(rawUrl, rule) {
    const u = tryHttpUrl(rawUrl);
    const re = compileRule(rule);
    if (!u || !re) return false;
    return re.test(withoutHash(u));
  }

  function urlMatchesAnyRule(rawUrl, rules) {
    const u = tryHttpUrl(rawUrl);
    if (!u) return false;
    const target = withoutHash(u);
    return parseRules(rules).some((rule) => {
      const re = compileRule(rule);
      return re ? re.test(target) : false;
    });
  }

  function originOf(rawUrl) {
    const u = tryHttpUrl(rawUrl);
    return u ? u.origin : "";
  }

  /**
   * The blacklist line used by "Disable on this site": the bare host. A bare
   * host rule already matches the host itself and every subdomain, any port and
   * path, so no "*." / "/*" decoration is needed. Returns "" for non-http(s).
   */
  function hostRuleForUrl(rawUrl) {
    const u = tryHttpUrl(rawUrl);
    return u ? u.hostname : "";
  }

  /**
   * Appends one rule to newline-separated rule text without duplicates, keeping
   * existing comments/order. Returns the new text. Empty input starts a list.
   */
  function appendRule(rulesText, rule) {
    const line = String(rule ?? "").trim();
    if (!line) return String(rulesText ?? "");
    const existing = parseRules(rulesText);
    if (existing.some((r) => r.toLowerCase() === line.toLowerCase())) {
      return String(rulesText ?? "").replace(/\s*$/, "");
    }
    const base = String(rulesText ?? "").replace(/\s+$/, "");
    return base ? `${base}\n${line}` : line;
  }

  /** Removes every line equal to `rule` (case-insensitive); preserves other lines. */
  function removeRule(rulesText, rule) {
    const line = String(rule ?? "").trim().toLowerCase();
    if (!line) return String(rulesText ?? "");
    return String(rulesText ?? "")
      .split(/\r?\n/)
      .filter((l) => l.trim().toLowerCase() !== line)
      .join("\n")
      .replace(/^\s+|\s+$/g, "");
  }

  /**
   * Detects a first-party Persona Web surface independently of which host the
   * hub is reached through. The stored hubUrl origin alone misses the same hub
   * opened over a different IP / LAN address / domain (127.0.0.1 vs
   * 10.x vs persona.example), which produced a duplicate Ask Persona pill next
   * to Persona Web's own selection toolbar.
   *
   * Signals collected by the content script from the live document:
   *  - hubOriginMatch: location origin equals the connected hubUrl/blockedOrigins
   *  - personaMeta:    apple-mobile-web-app-title/content == "Persona" (static index.html)
   *  - appShell:       rendered [data-app-shell] (signed-in application shell)
   */
  function isPersonaSurface(signals = {}) {
    if (!signals || typeof signals !== "object") return false;
    if (signals.hubOriginMatch) return true;
    if (signals.personaMeta === true) return true;
    if (signals.appShell === true) return true;
    return false;
  }

  /**
   * Single decision for showing the selection button.
   *
   * opts.mode: "blacklist" (default; a matching rule hides the button) or
   *            "whitelist" (the button appears only on a matching rule).
   * opts.rules: string[] or newline-separated text.
   * opts.hubUrl / opts.blockedOrigins: connected Persona hub origins that are ALWAYS
   *            excluded, in either mode, because Persona Web already offers its own
   *            in-page selection comments and the two bubbles would overlap.
   * opts.personaMeta / opts.appShell: first-party page markers (see isPersonaSurface).
   */
  function isSelectionButtonAllowed(rawUrl, opts = {}) {
    const u = tryHttpUrl(rawUrl);
    if (!u) return false;
    if (!opts || typeof opts !== "object") return false;

    const blocked = Array.isArray(opts.blockedOrigins) ? opts.blockedOrigins.slice() : [];
    if (opts.hubUrl) blocked.push(opts.hubUrl);
    let hubOriginMatch = false;
    for (const candidate of blocked) {
      const origin = originOf(candidate);
      if (origin && origin === u.origin) {
        hubOriginMatch = true;
        break;
      }
    }
    if (isPersonaSurface({ hubOriginMatch, personaMeta: opts.personaMeta, appShell: opts.appShell })) {
      return false;
    }

    const matched = urlMatchesAnyRule(u.href, opts.rules);
    return normalizeMode(opts.mode) === MODE_WHITELIST ? matched : !matched;
  }

  /**
   * Fail-closed gate used by the content script. Before the first settings read
   * resolves (`ready === false`) the button must stay hidden, otherwise a fast
   * selection could flash the button under the implicit empty-blacklist default.
   * A detected first-party Persona surface stays hidden even once ready.
   */
  function resolveSelectionGate(input = {}) {
    if (!input || typeof input !== "object") return false;
    const { ready = false, url, mode, rules, hubUrl, blockedOrigins, personaMeta, appShell } = input;
    if (!ready) return false;
    return isSelectionButtonAllowed(url, { mode, rules, hubUrl, blockedOrigins, personaMeta, appShell });
  }

  root.PersonaUrlRules = {
    MODE_BLACKLIST,
    MODE_WHITELIST,
    normalizeMode,
    parseRules,
    compileRule,
    urlMatchesRule,
    urlMatchesAnyRule,
    originOf,
    hostRuleForUrl,
    appendRule,
    removeRule,
    isPersonaSurface,
    isSelectionButtonAllowed,
    resolveSelectionGate,
  };
})(typeof globalThis !== "undefined" ? globalThis : this);
