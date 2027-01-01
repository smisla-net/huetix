import { exactPaymentIntent, OwnerPaymentFailure, type OwnerCheckout, type OwnerPaymentIntent } from "./payment-wire.ts";

export type OwnerPaymentLease = Readonly<{
  current: () => boolean;
  confirm: (signal: AbortSignal) => Promise<boolean>;
  send: (intent: OwnerPaymentIntent, signal: AbortSignal) => Promise<OwnerCheckout>;
}>;
export type OwnerPaymentView =
  | { kind: "idle" | "pending" | "invalid" | "conflict" | "unconfirmed" }
  | { kind: "verified"; checkout: OwnerCheckout; intent: OwnerPaymentIntent };

type Turn = { lease: OwnerPaymentLease; controller: AbortController; dispatched: boolean };

export class OwnerPaymentFlow {
  #state: OwnerPaymentView = { kind: "idle" };
  #turn?: Turn;
  #receipt?: OwnerPaymentLease;
  #opening?: AbortController;
  private readonly capture: () => OwnerPaymentLease | undefined;
  private readonly changed: (view: OwnerPaymentView) => void;

  constructor(capture: () => OwnerPaymentLease | undefined, changed: (view: OwnerPaymentView) => void) {
    this.capture = capture;
    this.changed = changed;
  }
  private show(view: OwnerPaymentView): void {
    this.#state = view;
    this.changed(view);
  }

  // The owner controller calls this on route/session/project changes. An
  // in-flight request can be canceled locally but its effect is unresolved.
  scopeChanged(): void {
    if (this.#turn && !this.#turn.lease.current()) {
      const turn = this.#turn;
      this.#turn = undefined;
      turn.controller.abort();
      this.show({ kind: turn.dispatched ? "unconfirmed" : "idle" });
    }
    if (this.#receipt && !this.#receipt.current()) {
      this.#opening?.abort();
      this.#receipt = undefined;
      this.show({ kind: "idle" });
    } else if (!this.#turn && this.#state.kind === "invalid") {
      this.show({ kind: "idle" });
    }
  }

  async submit(reference: string, amount: string): Promise<void> {
    if (this.#turn || (this.#state.kind !== "idle" && this.#state.kind !== "invalid")) return;
    const lease = this.capture();
    if (!lease?.current()) return;
    const intent = exactPaymentIntent(reference, amount);
    if (!intent) { this.show({ kind: "invalid" }); return; }
    const turn = { lease, controller: new AbortController(), dispatched: false };
    this.#turn = turn;
    this.show({ kind: "pending" });
    if (this.#turn !== turn) return;
    if (!lease.current()) {
      this.#turn = undefined;
      this.show({ kind: "idle" }); // No request left this document.
      return;
    }
    try {
      turn.dispatched = true;
      const checkout = await lease.send(intent, turn.controller.signal);
      if (this.#turn !== turn) return;
      this.#turn = undefined;
      if (!lease.current()) { this.show({ kind: "unconfirmed" }); return; }
      this.#receipt = lease;
      this.show({ kind: "verified", checkout, intent });
    } catch (error) {
      if (this.#turn !== turn) return;
      this.#turn = undefined;
      if (lease.current() && error instanceof OwnerPaymentFailure && error.kind !== "unconfirmed") {
        this.show({ kind: error.kind });
      } else this.show({ kind: "unconfirmed" });
    }
  }

  async verifyOpen(checkout: OwnerCheckout): Promise<boolean> {
    if (this.#opening || !this.canOpen(checkout)) return false;
    const original = this.#receipt;
    if (!original) return false;
    const controller = new AbortController();
    this.#opening = controller;
    try {
      // Read-only verification of the SAME proof. Never replace that proof,
      // even if another tab changed the browser cookie since publication.
      return await original.confirm(controller.signal) && !controller.signal.aborted &&
        this.#receipt === original && this.canOpen(checkout);
    } catch { return false; }
    finally { if (this.#opening === controller) this.#opening = undefined; }
  }

  canOpen(checkout: OwnerCheckout): boolean {
    if (this.#state.kind !== "verified" || this.#state.checkout !== checkout || !this.#receipt?.current()) {
      this.scopeChanged();
      return false;
    }
    return true;
  }
}
