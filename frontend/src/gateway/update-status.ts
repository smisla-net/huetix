export const installationUpdateStatusAccept = "application/json;profile=huetix-installation-release-status-v3" as const;
const offered = ["available", "incompatible"] as const;
const maxLifetime = 14 * 24 * 60 * 60;
const encoder = new TextEncoder();
const imagePattern = /^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\/[a-z0-9]+(?:[._-][a-z0-9]+)*)+@sha256:[a-f0-9]{64}$/u;

export type ReleaseNote = Readonly<{ version: string; summary: string }>;
export type ReleaseDetails = Readonly<{
  publishedAt: number;
  expiresAt: number;
  installedSchema: number;
  targetSchema: number;
  image?: string;
  history?: readonly ReleaseNote[];
  syncedAt?: number;
}>;
const states = ["unavailable", "not_configured", "unverified", "stale", "downgrade_or_conflict", "artifact_mismatch",
  "verified_pending_record", "current", ...offered] as const;
export type InstallationUpdateStatus = Readonly<{
  state: typeof states[number];
  buildSHA?: string;
  installedVersion?: string;
  candidateVersion?: string;
  release?: ReleaseDetails;
}>;
export type InstallationUpdateStatusLease = Readonly<{
  current(): boolean;
  read(signal: AbortSignal): Promise<InstallationUpdateStatus>;
}>;

const allowed = new Set(["update_state", "build_sha", "installed_version", "candidate_version", "release"]);
const releaseKeys = new Set(["published_at", "expires_at", "installed_schema", "target_schema", "image", "history", "synced_at"]);
const has = Object.hasOwn;
function record(input: unknown): input is Record<string, unknown> {
  return typeof input === "object" && input !== null && !Array.isArray(input) &&
    Object.getPrototypeOf(input) === Object.prototype;
}
function positiveInteger(n: unknown, max = Number.MAX_SAFE_INTEGER): n is number {
  return typeof n === "number" && Number.isSafeInteger(n) && n > 0 && n <= max;
}
function imageReference(value: unknown): value is string {
  if (typeof value !== "string" || value.length > 128 + 72 || imagePattern.exec(value)?.[0] !== value) return false;
  return !value.endsWith("0".repeat(64));
}
function version(v: unknown): v is string {
  return typeof v === "string" && v.length <= 32 && v !== "0.0.0" &&
    /^(?:0|[1-9][0-9]{0,9})\.(?:0|[1-9][0-9]{0,9})\.(?:0|[1-9][0-9]{0,9})$/u.exec(v)?.[0] === v &&
    v.split(".").every(part => Number(part) <= 0xffff_ffff);
}
function compare(a: string, b: string): number {
  const x = a.split(".").map(Number), y = b.split(".").map(Number);
  return x[0] - y[0] || x[1] - y[1] || x[2] - y[2];
}

function releaseDetails(input: unknown, state: "available" | "current" | "incompatible", subject: string, now: number): ReleaseDetails | undefined {
  if (!record(input) || Object.keys(input).some(key => !releaseKeys.has(key))) return;
  const { published_at, expires_at, installed_schema, target_schema, image, history, synced_at } = input;
  if (!positiveInteger(published_at, now) || !positiveInteger(expires_at, published_at + maxLifetime) ||
      expires_at <= now || expires_at <= published_at ||
      !positiveInteger(installed_schema, 0xffff_ffff) || !positiveInteger(target_schema, 0xffff_ffff)) return;
  if ((state === "current" && installed_schema !== target_schema) ||
      (state === "available" && target_schema < installed_schema)) return;
  const actionable = state === "available" && installed_schema === target_schema;
  if (has(input, "image") !== actionable || (actionable && !imageReference(image))) return;
  if (has(input, "synced_at") && !positiveInteger(synced_at, now)) return;

  let notes: ReleaseNote[] | undefined;
  if (has(input, "history")) {
    if (!Array.isArray(history) || history.length < 1 || history.length > 6) return;
    notes = [];
    let previous: string | undefined;
    for (const entry of history) {
      if (!record(entry) || Object.keys(entry).length !== 2 || !has(entry, "version") || !has(entry, "summary") ||
          !version(entry.version) || (previous ? compare(previous, entry.version) <= 0 : entry.version !== subject) ||
          typeof entry.summary !== "string" || !entry.summary || entry.summary.trim() !== entry.summary ||
          /[^\p{L}\p{M}\p{N}\p{P}\p{S} ]|[<>]/u.test(entry.summary) ||
          encoder.encode(entry.summary).byteLength > 400) return;
      notes.push(Object.freeze({ version: entry.version, summary: entry.summary }));
      previous = entry.version;
    }
  }
  return Object.freeze({
    publishedAt: published_at, expiresAt: expires_at, installedSchema: installed_schema, targetSchema: target_schema,
    ...(actionable && typeof image === "string" ? { image } : {}),
    ...(notes ? { history: Object.freeze(notes) } : {}),
    ...(typeof synced_at === "number" ? { syncedAt: synced_at } : {})
  });
}

// The authenticated local snapshot is the only source for a release or its
// image. An older server may still return a build with its v2 projection.
export function parseInstallationUpdateStatus(input: unknown, nowMS = Date.now()): InstallationUpdateStatus | undefined {
  if (!Number.isFinite(nowMS) || !record(input) || !has(input, "update_state") || Object.keys(input).some(key => !allowed.has(key))) return;
  const data = input;
  const state = states.find(s => s === data.update_state);
  if (!state) return;
  const { build_sha: buildSHA, installed_version: installedVersion, candidate_version: candidateVersion } = data;
  const checked = state !== "unavailable" && state !== "not_configured";
  const candidate = state === "available" || state === "incompatible";
  const positive = candidate || state === "current";
  const knownBuild = typeof buildSHA === "string" && /^[0-9a-f]{40}$/u.exec(buildSHA)?.[0] === buildSHA &&
    buildSHA !== "0".repeat(40);
  if (has(data, "build_sha") !== knownBuild || (checked && !knownBuild)) return;
  if (has(data, "installed_version") !== checked || (checked && !version(installedVersion))) return;
  if (has(data, "candidate_version") !== candidate || (!positive && has(data, "release"))) return;
  if (candidate && (!version(installedVersion) || !version(candidateVersion) ||
      compare(candidateVersion, installedVersion) < (state === "available" ? 1 : 0))) return;
  if (positive && !has(data, "release")) return Object.freeze({ state: "unavailable", buildSHA: buildSHA as string });
  const subject = (candidate ? candidateVersion : installedVersion) as string;
  const release = positive ? releaseDetails(data.release, state, subject, Math.floor(nowMS / 1_000)) : undefined;
  if (positive && !release) return;
  return Object.freeze({ state, ...(knownBuild ? { buildSHA } : {}),
    ...(checked && typeof installedVersion === "string" ? { installedVersion } : {}),
    ...(candidate && typeof candidateVersion === "string" ? { candidateVersion } : {}),
    ...(release ? { release } : {}) });
}

// Only previously admitted client snapshots select an explanation. Missing or
// rejected readback is not a publisher verdict and never offers an update.
const statusMessages = {
  unavailable: "settings.releaseUnknown",
  not_configured: "settings.releaseFeedOff",
  unverified: "settings.releaseUnverified",
  stale: "settings.releaseStale",
  downgrade_or_conflict: "settings.releaseHistoryConflict",
  artifact_mismatch: "settings.releaseArtifactMismatch",
  verified_pending_record: "settings.releasePending",
  current: "settings.releaseCurrent",
  available: "settings.releaseAvailable",
  incompatible: "settings.releaseIncompatible",
} as const satisfies Record<InstallationUpdateStatus["state"], string>;

export function installationUpdateStatusMessage(requested: boolean, status?: InstallationUpdateStatus) {
  if (!requested) return "settings.releaseNotChecked";
  return status ? statusMessages[status.state] : statusMessages.unavailable;
}

// This helper only builds copyable text for an existing Compose project.
// Never accept shell syntax or option names in the operator's service field.
export function composeUpdateCommand(service: string): string | undefined {
  if (!service || /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$/u.exec(service)?.[0] !== service) return;
  return `docker compose pull ${service} && docker compose up -d --no-deps ${service}`;
}
