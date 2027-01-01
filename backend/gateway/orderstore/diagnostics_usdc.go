package orderstore

import "context"

// The pinned BSC token must be part of both the invoice scope and the exact
// receipt tuple. The mounted regression issues with the stock USDC constant.
const invoiceDiagnosticsUSDCContract = "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d"

// ReadBSCInvoiceDiagnostics is selected only for the installed USDC schema,
// independently of live source/readiness or USDC issuance. It is still a
// single authorized project/trade lookup and never reads callback payloads.
func (s *Store) ReadBSCInvoiceDiagnostics(ctx context.Context, project, trade string) (InvoiceDiagnostics, error) {
	return s.readInvoiceDiagnostics(ctx, project, trade, true)
}

// Keep the schema-7 query separate: mentioning an unavailable USDC relation
// in a CASE or guarded join still fails before PostgreSQL evaluates predicates.
// Within the extended profile, the canonical receipt is keyed by the same
// (chain, transaction, receipt-local ordinal) as the shared effect. A USDC
// candidate alone never supplies evidence without its exact promoted twin.
const bscInvoiceDiagnosticsSQL = `
SELECT o.trade_id, CASE WHEN o.status='waiting' AND o.expires_at<=clock_timestamp()
                        THEN 'expired' ELSE o.status END,
       o.created_at,o.expires_at,e.event_id,b.event_id,r.paid_event_id,
       p.block_time,p.incident,d.state,d.attempts,d.due_at,d.last_error,d.delivered_at,o.method
FROM huetix_m0.orders o
LEFT JOIN huetix_m0.payment_effects e ON (e.project_id,e.trade_id)=(o.project_id,o.trade_id)
LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.project_id,b.trade_id)=(e.event_id,o.project_id,o.trade_id)
LEFT JOIN huetix_m0.settlement_results r ON (r.chain_id,r.tx_hash,r.ordinal)=(e.chain_id,e.tx_hash,e.ordinal)
  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,o.project_id,o.trade_id)
  AND r.disposition='booked'
LEFT JOIN LATERAL (
  SELECT i.block_time,
         CASE WHEN o.method='usdc.bep20' THEN i.incident OR u.incident ELSE i.incident END AS incident
  FROM huetix_m0.inbox i
  LEFT JOIN huetix_m0.usdc_inbox u ON o.method='usdc.bep20'
    AND (u.chain_id,u.tx_hash,u.ordinal)=(i.chain_id,i.tx_hash,i.ordinal)
    AND (u.event_id,u.project_id,u.recipient)=(e.event_id,o.project_id,o.usdc_watch_recipient)
    AND (u.contract,u.topics,u.data,u.sender,u.recipient,u.raw_amount,u.block_hash,u.block_height,u.block_time,u.tx_index,u.global_index)
       =(i.contract,i.topics,i.data,i.sender,i.recipient,i.raw_amount,i.block_hash,i.block_height,i.block_time,i.tx_index,i.global_index)
  WHERE (i.chain_id,i.tx_hash,i.ordinal)=(e.chain_id,e.tx_hash,e.ordinal)
    AND i.chain_id=o.chain_id AND (i.contract,i.recipient,i.raw_amount)=(o.token_contract,o.recipient,o.payable_raw)
    AND i.block_height>=o.start_height AND i.block_time BETWEEN 1 AND 253402300798
    AND ((o.method='usdt.bep20' AND i.state='settled')
      OR (o.method='usdc.bep20' AND i.state='usdc_recorded' AND u.event_id IS NOT NULL))
) p ON true
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
WHERE (o.project_id,o.trade_id,o.chain_id)=($1,$2,$3)
  AND ((o.method='usdt.bep20' AND o.token_contract=$4)
    OR (o.method='usdc.bep20' AND o.token_contract=$5))`
