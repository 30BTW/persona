import { createHash, createSign, generateKeyPairSync } from "node:crypto";

function derLength(len: number): Buffer {
  if (len < 0x80) return Buffer.from([len]);
  const bytes: number[] = [];
  let n = len;
  while (n > 0) {
    bytes.unshift(n & 0xff);
    n >>= 8;
  }
  return Buffer.from([0x80 | bytes.length, ...bytes]);
}
const derTag = (tag: number, content: Buffer): Buffer => Buffer.concat([Buffer.from([tag]), derLength(content.length), content]);
const derSequence = (...items: Buffer[]): Buffer => derTag(0x30, Buffer.concat(items));
const derBitString = (content: Buffer): Buffer => derTag(0x03, Buffer.concat([Buffer.from([0x00]), content]));
const derOID = (oidBytes: number[]): Buffer => derTag(0x06, Buffer.from(oidBytes));

export function makeSelfSignedCert(): { key: string; cert: string; pin: string } {
  const { publicKey, privateKey } = generateKeyPairSync("ec", { namedCurve: "prime256v1" });
  const spki = publicKey.export({ type: "spki", format: "der" });
  const pin = createHash("sha256").update(spki).digest("base64url");
  const sigAlg = derSequence(derOID([0x2a, 0x86, 0x48, 0xce, 0x3d, 0x04, 0x03, 0x02]));
  const cn = derSequence(derTag(0x31, derSequence(derOID([0x55, 0x04, 0x03]), derTag(0x0c, Buffer.from("127.0.0.1", "utf8")))));
  const validity = derSequence(
    derTag(0x17, Buffer.from("250101000000Z", "ascii")),
    derTag(0x17, Buffer.from("350101000000Z", "ascii")),
  );
  const tbs = derSequence(derTag(0xa0, derTag(0x02, Buffer.from([0x02]))), derTag(0x02, Buffer.from([0x01])), sigAlg, cn, validity, cn, spki);
  const signature = createSign("SHA256").update(tbs).sign(privateKey);
  const certDer = derSequence(tbs, sigAlg, derBitString(signature));
  const b64 = certDer.toString("base64").match(/.{1,64}/g)!.join("\n");
  return {
    key: privateKey.export({ type: "pkcs8", format: "pem" }).toString(),
    cert: `-----BEGIN CERTIFICATE-----\n${b64}\n-----END CERTIFICATE-----\n`,
    pin,
  };
}
