import { randomBytes } from "node:crypto";
import { readFile, rename, unlink, writeFile } from "node:fs/promises";
import { request as httpRequest } from "node:http";
import { isIP } from "node:net";
import { connect as tlsConnect } from "node:tls";
import type { TLSSocket } from "node:tls";
import { isLoopbackHost } from "./connect-input.js";
import { PROBE_TIMEOUT_MS, derToPem } from "./hub-route.js";
import type { RouteCandidate } from "./hub-route.js";
import type { SavedHubRoute } from "./hub-group.js";
import { allowPinnedSessionRequest, verifyPinnedCertificate } from "./tls-pin.js";
import { inHub, parseHubAddress } from "./urls.js";
import type { HubAddress } from "./urls.js";

const DEVICE_TOKEN = /^jd_[A-Za-z0-9_-]{16,256}$/;
const MAX_CREDENTIALS = 16;
const MAX_ADDRESSES = 64;

export interface CredentialCipher {
  readonly available: () => boolean;
  readonly encrypt: (plain: string) => Buffer;
  readonly decrypt: (sealed: Buffer) => string;
}

interface GroupCredential {
  readonly token: string;
  readonly addresses: readonly string[];
}

export function isDeviceToken(value: unknown): value is string {
  return typeof value === "string" && DEVICE_TOKEN.test(value);
}

export function signInKey(route: SavedHubRoute | undefined): string | undefined {
  return route?.hubId ? JSON.stringify([route.hubId, route.primary]) : undefined;
}

function secureAddress(raw: string): string | undefined {
  try {
    const { url } = parseHubAddress(raw);
    return url.protocol === "https:" || (url.protocol === "http:" && isLoopbackHost(url.hostname)) ? url.href : undefined;
  } catch {
    return undefined;
  }
}

export function hasSecureChannel(address: string): boolean {
  return secureAddress(address) !== undefined;
}

function parseCredential(plain: string): GroupCredential | undefined {
  try {
    const value = JSON.parse(plain) as { token?: unknown; addresses?: unknown } | null;
    if (!value || !isDeviceToken(value.token) || !Array.isArray(value.addresses)) return undefined;
    const addresses = value.addresses.filter((url): url is string => typeof url === "string" && secureAddress(url) === url);
    return { token: value.token, addresses: addresses.slice(0, MAX_ADDRESSES) };
  } catch {
    return undefined;
  }
}

export class GroupCredentialStore {
  private readonly credentials = new Map<string, GroupCredential>();
  private readonly sealed = new Map<string, string>();
  private writes: Promise<void> = Promise.resolve();

  constructor(private readonly file: string, private readonly cipher: CredentialCipher) {}

  async load(): Promise<void> {
    let raw: string;
    try { raw = await readFile(this.file, "utf8"); } catch { return; }
    try {
      const value = JSON.parse(raw) as { hubs?: unknown } | null;
      if (!value?.hubs || typeof value.hubs !== "object" || Array.isArray(value.hubs)) return;
      for (const [key, sealed] of Object.entries(value.hubs).slice(0, MAX_CREDENTIALS)) {
        if (typeof sealed === "string" && !this.credentials.has(key)) this.sealed.set(key, sealed);
      }
    } catch { return; }
  }

  private read(key: string): GroupCredential | undefined {
    const known = this.credentials.get(key);
    if (known) return known;
    const sealed = this.sealed.get(key);
    if (!sealed || !this.encrypts()) return undefined;
    try {
      const credential = parseCredential(this.cipher.decrypt(Buffer.from(sealed, "base64")));
      if (credential) this.credentials.set(key, credential);
      return credential;
    } catch {
      return undefined;
    }
  }

  private encrypts(): boolean {
    try { return this.cipher.available(); } catch { return false; }
  }

  private store(key: string, credential: GroupCredential): Promise<void> {
    this.credentials.delete(key);
    this.credentials.set(key, credential);
    this.sealed.delete(key);
    while (new Set([...this.credentials.keys(), ...this.sealed.keys()]).size > MAX_CREDENTIALS) {
      const oldest = [...this.sealed.keys(), ...this.credentials.keys()].find(known => known !== key);
      if (!oldest) break;
      this.credentials.delete(oldest);
      this.sealed.delete(oldest);
    }
    return this.save();
  }

  private save(): Promise<void> {
    const encrypts = this.encrypts();
    const hubs: Record<string, string> = Object.fromEntries(this.sealed);
    if (encrypts) {
      for (const [key, credential] of this.credentials) {
        try { hubs[key] = this.cipher.encrypt(JSON.stringify(credential)).toString("base64"); } catch { delete hubs[key]; }
      }
    }
    const operation = this.writes.then(async () => {
      if (Object.keys(hubs).length === 0) {
        await unlink(this.file).catch((error: NodeJS.ErrnoException) => { if (error.code !== "ENOENT") throw error; });
        return;
      }
      const temporary = `${this.file}.${process.pid}.${randomBytes(4).toString("hex")}.tmp`;
      try {
        await writeFile(temporary, JSON.stringify({ version: 1, hubs }), { mode: 0o600 });
        await rename(temporary, this.file);
      } finally {
        await unlink(temporary).catch(() => {});
      }
    });
    this.writes = operation.catch(() => {});
    return operation;
  }

  has(key: string): boolean {
    return Boolean(this.read(key));
  }

  holds(key: string, address: string): boolean {
    const url = secureAddress(address);
    return Boolean(url && this.read(key)?.addresses.includes(url));
  }

  matches(key: string, token: string): boolean {
    return this.read(key)?.token === token;
  }

  addresses(key: string): readonly string[] {
    return this.read(key)?.addresses ?? [];
  }

  async remember(key: string, token: string, address: string): Promise<boolean> {
    const url = secureAddress(address);
    if (!url || !isDeviceToken(token)) return false;
    const current = this.read(key);
    if (current?.token === token) {
      if (!current.addresses.includes(url)) await this.store(key, { token, addresses: [url, ...current.addresses].slice(0, MAX_ADDRESSES) });
      return true;
    }
    await this.store(key, { token, addresses: [url] });
    return true;
  }

  async allow(key: string, listedBy: string, addresses: readonly string[]): Promise<void> {
    const current = this.read(key);
    if (!current || !this.holds(key, listedBy)) return;
    await this.extend(key, current, addresses);
  }

  async allowManual(key: string, address: string): Promise<void> {
    const current = this.read(key);
    if (current) await this.extend(key, current, [address]);
  }

  private async extend(key: string, current: GroupCredential, added: readonly string[]): Promise<void> {
    const addresses = new Set(current.addresses);
    for (const address of added) {
      const url = secureAddress(address);
      if (url) addresses.add(url);
    }
    if (addresses.size === current.addresses.length) return;
    await this.store(key, { token: current.token, addresses: [...addresses].slice(0, MAX_ADDRESSES) });
  }

  async withdraw(key: string, removed: readonly string[]): Promise<void> {
    const current = this.read(key);
    const withdrawn = new Set(removed.map(secureAddress));
    const addresses = current?.addresses.filter(url => !withdrawn.has(url));
    if (!current || !addresses || addresses.length === current.addresses.length) return;
    if (addresses.length === 0) await this.forget(key);
    else await this.store(key, { token: current.token, addresses });
  }

  tokenFor(key: string, address: string): string | undefined {
    return address.startsWith("https:") && this.holds(key, address) ? this.read(key)?.token : undefined;
  }

  async forget(key: string, token?: string): Promise<boolean> {
    if (token !== undefined && !this.matches(key, token)) return false;
    const removed = this.credentials.delete(key);
    if (!this.sealed.delete(key) && !removed) return false;
    await this.save();
    return true;
  }
}

interface Handoff {
  readonly key: string;
  readonly hubId: string;
  readonly owner: HubAddress;
}

export class CredentialHandoffs {
  private readonly pending = new Map<number, Handoff>();

  allow(contentsId: number, handoff: Handoff): void {
    this.pending.set(contentsId, handoff);
  }

  take(contentsId: number, frameURL: string): Handoff | undefined {
    const handoff = this.pending.get(contentsId);
    this.pending.delete(contentsId);
    return handoff && inHub(handoff.owner, frameURL) ? handoff : undefined;
  }

  drop(contentsId: number): void {
    this.pending.delete(contentsId);
  }

  dropGroup(key: string): void {
    for (const [contentsId, handoff] of this.pending) if (handoff.key === key) this.pending.delete(contentsId);
  }
}

function openVerifiedSocket(candidate: RouteCandidate, signal: AbortSignal): Promise<TLSSocket> {
  const { url } = candidate.hub;
  const hostname = url.hostname.replace(/^\[|\]$/g, "");
  return new Promise((resolve, reject) => {
    const socket = tlsConnect({
      host: hostname,
      port: Number(url.port || 443),
      ...(isIP(hostname) ? {} : { servername: hostname }),
      rejectUnauthorized: !candidate.pin,
      ALPNProtocols: ["http/1.1"],
    });
    const abort = () => socket.destroy(new Error("ERR_ABORTED"));
    if (signal.aborted) abort();
    signal.addEventListener("abort", abort, { once: true });
    socket.once("close", () => signal.removeEventListener("abort", abort));
    socket.once("error", reject);
    socket.once("secureConnect", () => {
      if (candidate.pin) {
        const raw = socket.getPeerCertificate(false)?.raw;
        const certificateData = raw ? derToPem(raw) : "";
        if (verifyPinnedCertificate({ hostname, certificateData, verificationResult: "" }, candidate.pin) !== 0) {
          socket.destroy(Object.assign(new Error("ERR_CERT_AUTHORITY_INVALID"), { code: "ERR_CERT_AUTHORITY_INVALID" }));
          return;
        }
      }
      socket.on("error", () => {});
      resolve(socket);
    });
  });
}

export async function confirmDeviceToken(candidate: RouteCandidate, token: string, parent: AbortSignal): Promise<boolean> {
  const target = new URL("api/v1/machines", candidate.hub.url);
  if (target.protocol !== "https:" || !isDeviceToken(token) || !allowPinnedSessionRequest(target.href, candidate.pin)) return false;
  const signal = AbortSignal.any([parent, AbortSignal.timeout(PROBE_TIMEOUT_MS)]);
  let socket: TLSSocket;
  try { socket = await openVerifiedSocket(candidate, signal); } catch { return false; }
  return new Promise<boolean>(resolve => {
    const finish = (accepted: boolean) => { socket.destroy(); resolve(accepted); };
    const request = httpRequest({
      method: "GET",
      path: target.pathname,
      createConnection: () => socket,
      signal,
      headers: { host: target.host, accept: "application/json", authorization: `Bearer ${token}` },
    });
    request.once("response", response => finish(response.statusCode === 200));
    request.once("error", () => finish(false));
    request.end();
  });
}
