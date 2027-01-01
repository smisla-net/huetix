export type AddressPreview = "format-only" | "wrong-network" | "wrong-format";

const addressHRPs = new Set(["bc", "ltc", "tb", "bcrt", "tltc", "rltc"]);
const dataChars = "qpzry9x8gf2tvdw0s3jn54khce6mua7l";
const generators = [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3] as const;

export function previewReceiveAddress(address: unknown, expectedHRP: string): AddressPreview {
  if (typeof address !== "string" || address.length > 44) return "wrong-format";

  const separator = address.indexOf("1");
  if (separator < 1) return "wrong-format";
  const hrp = address.slice(0, separator);
  const data = address.slice(separator + 1);
  // Version zero, 32 five-bit words (exactly 20 bytes), six checksum words.
  // Allowed HRPs and data characters are all lowercase.
  if (!addressHRPs.has(hrp) || data.length !== 39 || data[0] !== "q") return "wrong-format";

  let check = 1;
  const push = (value: number) => {
    const top = check >>> 25;
    check = ((check & 0x1ffffff) << 5) ^ value;
    for (let i = 0; i < generators.length; i++) {
      if (((top >>> i) & 1) !== 0) check ^= generators[i];
    }
  };
  for (const character of hrp) push(character.charCodeAt(0) >>> 5);
  push(0);
  for (const character of hrp) push(character.charCodeAt(0) & 31);
  for (const character of data) {
    const word = dataChars.indexOf(character);
    if (word < 0) return "wrong-format";
    push(word);
  }
  // Witness v0 uses the original Bech32 checksum, including on Litecoin.
  if (check !== 1) return "wrong-format";
  return hrp === expectedHRP ? "format-only" : "wrong-network";
}

export function publicP2WPKHScript(address: unknown, expectedHRP: string): string | undefined {
  if (typeof address !== "string" || previewReceiveAddress(address, expectedHRP) !== "format-only") return;
  let script = "0014";
  let bits = 0, program = 0;
  for (const word of address.slice(expectedHRP.length + 2, -6)) {
    program = (program << 5) | dataChars.indexOf(word);
    bits += 5;
    if (bits >= 8) {
      bits -= 8;
      script += (program >> bits).toString(16).padStart(2, "0");
      program &= (1 << bits) - 1;
    }
  }
  return script;
}
