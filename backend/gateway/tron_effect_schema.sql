ALTER TABLE huetix_m0.tron_scan_watch
  ADD FOREIGN KEY(recipient_hex) REFERENCES huetix_m0.tron_recipients(recipient_hex);
ALTER TABLE huetix_m0.orders
  ADD FOREIGN KEY(method,tron_recipient_hex) REFERENCES huetix_m0.tron_scan_watch(method,recipient_hex);

ALTER TABLE huetix_m0.tron_inbox
  ADD UNIQUE(network,tx_id,event_kind,event_index,method,recipient_hex,amount_raw);

ALTER TABLE huetix_m0.payment_effects
  ADD COLUMN tron_network text,
  ADD COLUMN tron_tx_id text,
  ADD COLUMN tron_event_kind text,
  ADD COLUMN tron_event_index integer,
  ADD COLUMN tron_method text,
  ADD COLUMN tron_recipient_hex text,
  ADD COLUMN tron_raw numeric,
  ADD COLUMN tron_typed boolean GENERATED ALWAYS AS (tron_tx_id IS NOT NULL) STORED,
  ADD FOREIGN KEY(trade_id,tron_typed) REFERENCES huetix_m0.orders(trade_id,tron_typed),
  ADD UNIQUE(tron_network,tron_tx_id,tron_event_kind,tron_event_index),
  ADD FOREIGN KEY(tron_network,tron_tx_id,tron_event_kind,tron_event_index,tron_method,tron_recipient_hex,tron_raw)
    REFERENCES huetix_m0.tron_inbox(network,tx_id,event_kind,event_index,method,recipient_hex,amount_raw),
  ADD FOREIGN KEY(trade_id,project_id,tron_method,tron_recipient_hex,tron_raw)
    REFERENCES huetix_m0.orders(trade_id,project_id,method,tron_recipient_hex,payable_raw);

DO $tron$ DECLARE old_check text; BEGIN
 SELECT pg_get_expr(conbin,conrelid) INTO old_check FROM pg_constraint
 WHERE conrelid='huetix_m0.payment_effects'::regclass AND conname='m0_effect_rail_shape_v_bnb'
   AND contype='c' AND convalidated;
 IF NOT FOUND OR old_check NOT LIKE '%bnb_tx_hash%' OR old_check NOT LIKE '%ton_tx_hash%' THEN
   RAISE EXCEPTION 'expected validated twelve-step payment effect rail shape';
 END IF;
 ALTER TABLE huetix_m0.payment_effects DROP CONSTRAINT m0_effect_rail_shape_v_bnb;
 EXECUTE format('ALTER TABLE huetix_m0.payment_effects ADD CONSTRAINT m0_effect_rail_shape_tron CHECK (
   (NOT tron_typed AND (%s)
     AND tron_network IS NULL AND tron_event_kind IS NULL AND tron_event_index IS NULL
     AND tron_method IS NULL AND tron_recipient_hex IS NULL AND tron_raw IS NULL)
   OR
   (tron_typed AND chain_id IS NULL AND tx_hash IS NULL AND ordinal IS NULL
     AND ton_network IS NULL AND ton_account_raw IS NULL AND ton_tx_hash IS NULL
     AND bnb_tx_hash IS NULL AND bnb_recipient IS NULL AND bnb_raw_wei IS NULL
     AND tron_network IS NOT NULL AND tron_network=%L
     AND tron_event_kind IS NOT NULL AND tron_event_index IS NOT NULL AND tron_event_index>=0
     AND tron_method IS NOT NULL AND tron_recipient_hex IS NOT NULL AND tron_raw IS NOT NULL
     AND event_id=tron_network || '':'' || tron_tx_id || '':'' || tron_event_kind || '':'' || tron_event_index::text)
 )',old_check,'tron-mainnet');
END $tron$;

CREATE TABLE huetix_m0.tron_dispositions (
  network text NOT NULL,
  tx_id text NOT NULL,
  event_kind text NOT NULL,
  event_index integer NOT NULL,
  disposition text NOT NULL,
  project_id text NOT NULL REFERENCES huetix_m0.projects(id),
  trade_id text REFERENCES huetix_m0.orders(trade_id),
  paid_event_id text UNIQUE,
  PRIMARY KEY(network,tx_id,event_kind,event_index),
  FOREIGN KEY(network,tx_id,event_kind,event_index)
    REFERENCES huetix_m0.tron_inbox(network,tx_id,event_kind,event_index),
  FOREIGN KEY(paid_event_id,project_id,trade_id)
    REFERENCES huetix_m0.callback_outbox(event_id,project_id,trade_id),
  CHECK ((disposition='booked' AND trade_id IS NOT NULL AND paid_event_id IS NOT NULL)
    OR (disposition IN ('cancelled','already_paid') AND trade_id IS NOT NULL AND paid_event_id IS NULL)
    OR (disposition IN ('unmatched','ambiguous','legacy_boundary') AND trade_id IS NULL AND paid_event_id IS NULL))
);
CREATE TRIGGER protect_tron_disposition BEFORE UPDATE OR DELETE ON huetix_m0.tron_dispositions
  FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
