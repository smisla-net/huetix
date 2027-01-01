export type FiatDraftInput = Readonly<{
  fiat_per_usdt: string; min_fiat: string; max_fiat: string;
  min_fiat_per_usdt: string; max_fiat_per_usdt: string;
  starts_at: string; expires_at: string; max_adjustment_cents: 0 | 1 | 2 | 3 | 4;
}>;

type FiatDraftBound = Readonly<{ fiat: string; minor: string; base_usdt: string }>;
export type FiatDraftResult = Readonly<{ minimum: FiatDraftBound; maximum: FiatDraftBound }>;

function exact(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value) &&
    Object.keys(value).length === keys.length && keys.every(key => Object.hasOwn(value, key));
}

// A UTC-labelled datetime-local control has no time zone; never interpret
// the value in the browser's actual zone.
export function fiatDraftUTC(value: string): string {
  return /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2})?$/u.exec(value)?.[0] === value
    ? value + (value.length === 16 ? ":00Z" : "Z") : "";
}

type FiatDraftMoney = Pick<FiatDraftInput, "fiat_per_usdt" | "min_fiat" | "max_fiat" |
  "min_fiat_per_usdt" | "max_fiat_per_usdt">;

// Match the wire spelling and digit limits without converting or rounding.
// A lone comma may be a decimal separator, never a grouping separator.
function draftNumber(value: string, places: number | "rate", allowComma: boolean): string | undefined {
  const maximumWhole = places === "rate" ? 64 : 29;
  const maximumFraction = places === "rate" ? 64 : places;
  const maximumDigits = places === "rate" ? 64 : maximumWhole + maximumFraction;
  if (value.length > maximumDigits + 1) return;
  const match = /^(0|[1-9][0-9]*)(?:([.,])([0-9]+))?$/u.exec(value);
  if (!match || match[0] !== value) return;
  const [, whole, separator, fraction = ""] = match;
  if ((separator === "," && !allowComma) || whole.length > maximumWhole ||
      fraction.length > maximumFraction || whole.length + fraction.length > maximumDigits ||
      !/[1-9]/u.test(whole + fraction)) return;
  return separator ? whole + "." + fraction : whole;
}

export function canonicalFiatDraftMoney(input: FiatDraftMoney, places: number,
                                        allowComma: boolean): FiatDraftMoney | undefined {
  if (![0, 1, 2, 3].includes(places)) return;
  const fiat_per_usdt = draftNumber(input.fiat_per_usdt, "rate", allowComma);
  const min_fiat = draftNumber(input.min_fiat, places, allowComma);
  const max_fiat = draftNumber(input.max_fiat, places, allowComma);
  const min_fiat_per_usdt = draftNumber(input.min_fiat_per_usdt, "rate", allowComma);
  const max_fiat_per_usdt = draftNumber(input.max_fiat_per_usdt, "rate", allowComma);
  if (!fiat_per_usdt || !min_fiat || !max_fiat || !min_fiat_per_usdt || !max_fiat_per_usdt) return;
  return Object.freeze({ fiat_per_usdt, min_fiat, max_fiat, min_fiat_per_usdt, max_fiat_per_usdt });
}

function draftBound(raw: unknown, places: number, given: string): FiatDraftBound | undefined {
  if (!exact(raw, ["fiat", "minor", "base_usdt"]) || typeof raw.fiat !== "string" ||
      typeof raw.minor !== "string" || raw.minor.length > 29 + places ||
      /^[1-9][0-9]*$/u.exec(raw.minor)?.[0] !== raw.minor ||
      typeof raw.base_usdt !== "string" || raw.base_usdt.length > 82 ||
      /^(?:0|[1-9][0-9]*)\.[0-9]{2}$/u.exec(raw.base_usdt)?.[0] !== raw.base_usdt || raw.base_usdt === "0.00" ||
      draftNumber(given, places, false) !== given) return;
  const [whole, fraction = ""] = given.split(".");
  const padded = fraction.padEnd(places, "0");
  if ((whole + padded).replace(/^0+/u, "") !== raw.minor ||
      (places === 0 ? whole : whole + "." + padded) !== raw.fiat) return;
  return Object.freeze({ fiat: raw.fiat, minor: raw.minor, base_usdt: raw.base_usdt });
}

// No JavaScript quote arithmetic: only validate response shape and echo of
// the two exact input amounts. The server runs the ordinary payment code.
export function fiatDraftResult(value: unknown, code: string, places: number,
                                input: FiatDraftInput): FiatDraftResult | undefined {
  if (!exact(value, ["schema", "fiat", "minor_units", "saved", "minimum", "maximum"]) ||
      value.schema !== "huetix-manual-fiat-rule-draft-v1" || value.fiat !== code ||
      value.minor_units !== places || ![0, 1, 2, 3].includes(places) || value.saved !== false) return;
  const minimum = draftBound(value.minimum, places, input.min_fiat);
  const maximum = draftBound(value.maximum, places, input.max_fiat);
  if (!minimum || !maximum || BigInt(minimum.minor) > BigInt(maximum.minor)) return;
  return Object.freeze({ minimum, maximum });
}
