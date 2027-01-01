import { hasOwnerNoStore } from "../owner-no-store.ts";
import { readGatewayWire } from "./orders.ts";

export const deviceKinds = ["mobile", "tablet", "desktop", "unknown"] as const;
type Device = typeof deviceKinds[number];
export type Audience = {
  week: string;
  mode: "off" | "country" | "device" | "both";
  state: "off" | "unpublished" | "available";
  countries: [string, number][];
  devices: [Device, number][];
};
export type AudienceLease = {
  current(): boolean;
  read(week: string, signal: AbortSignal): Promise<Audience>;
};
export function closedWeeks(now = Date.now()) {
  const monday = now - ((new Date(now).getUTCDay() + 6) % 7) * 86400000;
  return [1, 2, 3, 4].map(n => new Date(monday - n * 7 * 86400000).toISOString().slice(0, 10));
}

function check(ok: unknown): asserts ok {
  if (!ok) throw new Error("audience_unavailable");
}
function object(value: unknown, fields?: string): asserts value is Record<string, unknown> {
  check(value && typeof value === "object" && !Array.isArray(value));
  if (fields) check(Object.keys(value).sort().join(" ") === fields);
}
function rows(value: unknown, device: boolean, enabled: boolean): [string, number][] {
  object(value);
  const entries = Object.entries(value);
  check(enabled ? entries.length > 0 && entries.length <= 250 : !entries.length);
  return entries.map(([key, count]): [string, number] => {
    check(device ? deviceKinds.includes(key as Device) : /^(?:[A-Z]{2}|unknown)$/.test(key));
    check(typeof count === "number" && Number.isSafeInteger(count) && count >= 10 && count <= 1e9);
    return [key, count];
  }).sort((a,b) => b[1]-a[1] || a[0].localeCompare(b[0]));
}
export async function readAudience(reply: Response, project: string, week: string, signal: AbortSignal): Promise<Audience> {
  if (reply.status !== 200 || !hasOwnerNoStore(reply.headers.get("cache-control")) ||
      !/^prj_[a-f0-9]{32}$/.test(project) || reply.headers.get("x-huetix-report-project") !== project) {
    void reply.body?.cancel().catch(() => undefined);
    throw new Error("audience_unavailable");
  }
  const body = await readGatewayWire(reply, signal, 16384);
  object(body, "code data");
  const data = body.data;
  object(data, "countries devices mode state week");
  const { mode, state } = data;
  check(body.code === 200 && data.week === week && closedWeeks().includes(week));
  check(mode === "off" || mode === "country" || mode === "device" || mode === "both");
  if (state !== "available") {
    const expected = mode === "off" ? "off" : "unpublished";
    check(state === expected && data.devices === null && data.countries === null);
    return { week, mode, state: expected, countries: [], devices: [] };
  }
  check(mode !== "off");
  const countries = rows(data.countries, false, mode !== "device");
  const devices = rows(data.devices, true, mode !== "country") as [Device, number][];
  const sum = (r: [string, number][]) => r.reduce((n, item) => n + item[1], 0);
  check(sum(countries) <= 1e9 && sum(devices) <= 1e9 && (mode !== "both" || sum(countries) === sum(devices)));
  return { week, mode, state, countries, devices };
}
