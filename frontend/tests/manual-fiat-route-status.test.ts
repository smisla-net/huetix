import assert from "node:assert/strict";
import test from "node:test";
import { canRequestManualFiat, manualFiatInvoiceRoute, manualFiatNextStep, manualFiatRows, readManualFiatCatalogue } from "../src/owner-cookie/manual-fiat-policy.ts";

test("installation status reflects only the authenticated discovery shape, not invoice readiness", () => {
  const response = (route: string, readiness: string) => ({
    schema: "huetix-manual-fiat-discovery-v1", trade_type: "usdt.bep20",
    denominations: [{ fiat: "JPY", minor_units: 0 }], owner_invoice_creation: { route, readiness }
  });
  const off = readManualFiatCatalogue(response("not_mounted", "not_assessed"));
  const on = readManualFiatCatalogue(response("mounted", "not_assessed"));
  assert.ok(off && on);
  assert.equal(manualFiatInvoiceRoute(off), "not_mounted");
  assert.equal(manualFiatInvoiceRoute(on), "mounted");
  assert.equal(manualFiatInvoiceRoute({ ...on }), undefined);
  assert.equal(readManualFiatCatalogue(response("mounted", "ready")), undefined);
});

test("owner progresses from an admitted project's manual rule to server-side issuance check only", () => {
  const project = "prj_a000000000000000000000000000000b";
  const foreign = "prj_b000000000000000000000000000000a";
  const values = [{ fiat: "JPY", minor_units: 0 }, { fiat: "UAH", minor_units: 2 }, { fiat: "KWD", minor_units: 3 }];
  function accepted(route: "mounted" | "not_mounted") {
    return readManualFiatCatalogue({ schema: "huetix-manual-fiat-discovery-v1",
      trade_type: "usdt.bep20", denominations: values, owner_invoice_creation: { route, readiness: "not_assessed" } })!;
  }
  const on = accepted("mounted"), off = accepted("not_mounted");
  const bounds = { fiat_per_usdt: "7.0012345678901234567", min_fiat_per_usdt: "7.00", max_fiat_per_usdt: "8",
    min_fiat_minor: "1", max_fiat_minor: "12345678901", recorded_at: "2026-12-09T00:00:00Z",
    starts_at: "2026-12-10T00:00:00Z", expires_at: "2026-12-18T00:00:00Z", max_adjustment_cents: 3 };
  for (const { fiat, minor_units } of values) {
    for (const [state, step] of [
      ["missing", "review_or_publish_rule"], ["inactive", "review_or_publish_rule"],
      ["expired", "review_or_publish_rule"], ["scheduled", "wait_for_rule"], ["active", "request_server_check"]
    ]) {
      const wire = { fiat, minor_units, state, terms: state === "missing" ? null : bounds };
      const [row] = manualFiatRows(wire, project, [fiat], on)!;
      const [whenOff] = manualFiatRows(wire, project, [fiat], off)!;
      assert.equal(manualFiatNextStep(project, on, row), step);
      assert.equal(manualFiatNextStep(project, off, whenOff), "route_closed");
      assert.equal(manualFiatNextStep(foreign, on, row), undefined);
      assert.equal(manualFiatNextStep(project, off, row), undefined);
      assert.equal(manualFiatNextStep(project, on, { ...row }), undefined);
      assert.equal(canRequestManualFiat(project, on, row), state === "active");
      assert.equal(canRequestManualFiat(project, off, whenOff), false);
      if (row.state !== "missing") assert.equal(row.terms.rate, bounds.fiat_per_usdt);
    }
  }
});
