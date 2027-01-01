import { hasOwnerNoStore } from "../owner-no-store.ts";

export type CheckoutSupportWebMode = "installation_off" | "project_off" | "enabled";

export type CheckoutSupportStatus =
  | Readonly<{ kind: "loaded"; web: CheckoutSupportWebMode; telegram: "not_connected"; lifecycleV3?: true }>
  | Readonly<{ kind: "refused" | "unavailable" }>;

export type StatusScope = Readonly<{
  origin: string; csrf: string; projectID: string;
  current(): boolean;
  confirm(signal: AbortSignal): Promise<boolean>;
}>;

export type CheckoutSupportStatusReader = Readonly<{
  projectID: string;
  read(signal: AbortSignal): Promise<CheckoutSupportStatus>;
}>;

const unavailable = Object.freeze({ kind: "unavailable" as const });
const refused = Object.freeze({ kind: "refused" as const });

async function readBounded(response: Response): Promise<string> {
  if (!response.body) return "";
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", { fatal: true });
  let value = "", size = 0;
  try {
    for (;;) {
      const part = await reader.read();
      if (part.done) return value + decoder.decode();
      size += part.value.byteLength;
      if (size > 128) throw new Error("checkout_support_status_unavailable");
      value += decoder.decode(part.value, { stream: true });
    }
  } finally {
    void reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}

/** Capture the original verified owner's selected project, not a caller-supplied route. */
export function checkoutSupportStatusReader(scope: StatusScope, fetcher: typeof fetch): CheckoutSupportStatusReader {
  return Object.freeze({
    projectID: scope.projectID,
    async read(signal: AbortSignal): Promise<CheckoutSupportStatus> {
      if (!scope.current() || signal.aborted || /^prj_[0-9a-f]{32}$/.exec(scope.projectID)?.[0] !== scope.projectID ||
          /^[a-f0-9]{64}$/.exec(scope.csrf)?.[0] !== scope.csrf) return unavailable;
      const path = "/api/admin/projects/" + scope.projectID + "/checkout-support/status";
      const controller = new AbortController(), stop = () => controller.abort();
      const live = () => scope.current() && !signal.aborted && !controller.signal.aborted;
      signal.addEventListener("abort", stop, { once: true });
      const deadline = setTimeout(stop, 6_000);
      try {
        if (!await scope.confirm(controller.signal) || !live()) return unavailable;
        const response = await fetcher(path, {
          method: "GET", credentials: "same-origin", mode: "same-origin", redirect: "error", cache: "no-store",
          headers: { Accept: "application/json", "X-Huetix-CSRF": scope.csrf },
          signal: controller.signal
        });
        if (!live() || response.type !== "basic" || response.redirected || response.url !== scope.origin + path ||
            !hasOwnerNoStore(response.headers.get("cache-control")) ||
            (response.status !== 200 && response.status !== 404)) {
          void response.body?.cancel().catch(() => undefined);
          return unavailable;
        }
        const wire = await readBounded(response);
        if (!live() || !await scope.confirm(controller.signal) || !live()) return unavailable;
        if (response.status === 404) return wire === "" ? refused : unavailable;
        if (response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase() !== "application/json") return unavailable;
        const parsed: unknown = JSON.parse(wire);
        if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed) ||
            Object.keys(parsed).length !== 2) return unavailable;
        const { checkout_web: web, telegram_relay: telegram } = parsed as Record<string, unknown>;
        if ((web !== "installation_off" && web !== "project_off" && web !== "enabled") || telegram !== "not_connected") return unavailable;
        // Match exact compact server output; duplicate fields/different values
        // cannot be interpreted as a positive or 'off' capability.
        const expected = JSON.stringify({ checkout_web: web, telegram_relay: telegram });
        if (wire !== expected && wire !== expected + "\n") return unavailable;
        const lifecycle = response.headers.get("X-Huetix-Checkout-Support-Lifecycle");
        if (lifecycle !== null && (lifecycle !== "v3" || web !== "enabled")) return unavailable;
        return Object.freeze({ kind: "loaded", web, telegram, ...(lifecycle === "v3" ? { lifecycleV3: true as const } : {}) });
      } catch {
        return unavailable;
      } finally {
        clearTimeout(deadline);
        signal.removeEventListener("abort", stop);
      }
    }
  });
}
