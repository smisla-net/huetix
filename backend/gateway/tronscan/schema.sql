-- Forward-only extension; embedded by the migration owner. All timestamps in
-- monetary comparisons are integer UTC milliseconds, never tx creation time.
CREATE TABLE huetix_m0.tron_scan_watch (
 method text NOT NULL CHECK(method IN ('usdt.trc20','tron.trx')),
 recipient_hex text NOT NULL CHECK(recipient_hex ~ '^41[0-9a-f]{40}$' AND substr(recipient_hex,3)<>repeat('0',40)),
 start_height bigint NOT NULL CHECK(start_height>0), start_id text NOT NULL CHECK(start_id ~ '^[0-9a-f]{64}$'),
 start_ms bigint NOT NULL CHECK(start_ms>0), frontier_ms bigint NOT NULL CHECK(frontier_ms>=start_ms),
 head_height bigint NOT NULL CHECK(head_height>=start_height), head_ms bigint NOT NULL CHECK(head_ms>=start_ms),
 head_id text NOT NULL CHECK(head_id ~ '^[0-9a-f]{64}$'), checked_at timestamptz,
 page_served timestamptz NOT NULL DEFAULT '-infinity', receipt_served timestamptz NOT NULL DEFAULT '-infinity', last_lane integer NOT NULL DEFAULT 3 CHECK(last_lane BETWEEN 0 AND 3),
 generation bigint NOT NULL DEFAULT 0, lease_until timestamptz NOT NULL DEFAULT '-infinity',
 held boolean NOT NULL DEFAULT false, last_error text NOT NULL DEFAULT '',
 PRIMARY KEY(method,recipient_hex)
);
CREATE TABLE huetix_m0.tron_scan_tracks (
 method text NOT NULL, recipient_hex text NOT NULL, lane text NOT NULL CHECK(lane IN ('forward','overlap','invoice','audit')),
 job_key text NOT NULL, origin_ms bigint NOT NULL CHECK(origin_ms>0), until_ms bigint,
 cursor_ms bigint NOT NULL CHECK(cursor_ms>=origin_ms), cycle_hi bigint, page_lo bigint, page_hi bigint,
 fingerprint text NOT NULL DEFAULT '' CHECK(octet_length(fingerprint)<=4096), page_no bigint NOT NULL DEFAULT 0 CHECK(page_no>=0),
 next_due timestamptz NOT NULL DEFAULT clock_timestamp(), last_completed timestamptz, last_served timestamptz NOT NULL DEFAULT '-infinity',
 attempts integer NOT NULL DEFAULT 0 CHECK(attempts>=0), last_error text NOT NULL DEFAULT '',
 PRIMARY KEY(method,recipient_hex,lane,job_key), FOREIGN KEY(method,recipient_hex) REFERENCES huetix_m0.tron_scan_watch,
 CHECK ((lane='invoice') = (job_key<>'')), CHECK ((lane='invoice') = (until_ms IS NOT NULL)),
 CHECK (until_ms IS NULL OR until_ms>origin_ms),
 CHECK ((page_lo IS NULL)=(page_hi IS NULL)), CHECK (page_lo IS NULL OR (page_lo>=origin_ms AND page_hi>page_lo)),
 CHECK (page_lo IS NOT NULL OR (fingerprint='' AND page_no=0))
);
CREATE INDEX tron_scan_tracks_due ON huetix_m0.tron_scan_tracks(next_due,last_served);
-- Hashes of opaque continuation tokens are scoped to an immutable query and
-- cleared only once that window ends or starts again at page one.
CREATE TABLE huetix_m0.tron_scan_tokens (
 method text NOT NULL, recipient_hex text NOT NULL, lane text NOT NULL, job_key text NOT NULL,
 token_hash bytea NOT NULL CHECK(octet_length(token_hash)=32),
 PRIMARY KEY(method,recipient_hex,lane,job_key,token_hash),
 FOREIGN KEY(method,recipient_hex,lane,job_key) REFERENCES huetix_m0.tron_scan_tracks
);
CREATE TABLE huetix_m0.tron_receipt_jobs (
 method text NOT NULL, recipient_hex text NOT NULL, tx_id text NOT NULL CHECK(tx_id ~ '^[0-9a-f]{64}$'),
 windows int8multirange NOT NULL CHECK(NOT isempty(windows)),
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','verified','ignored','outside','boundary','held')),
 first_seen timestamptz NOT NULL DEFAULT clock_timestamp(), checked_at timestamptz, check_time_ms bigint,
 result_hash bytea CHECK(octet_length(result_hash)=32), reason text NOT NULL DEFAULT '', next_due timestamptz NOT NULL DEFAULT clock_timestamp(),
 last_served timestamptz NOT NULL DEFAULT '-infinity', attempts integer NOT NULL DEFAULT 0 CHECK(attempts>=0),
 last_error text NOT NULL DEFAULT '',
 PRIMARY KEY(method,recipient_hex,tx_id), FOREIGN KEY(method,recipient_hex) REFERENCES huetix_m0.tron_scan_watch
);
CREATE INDEX tron_receipt_jobs_due ON huetix_m0.tron_receipt_jobs(next_due,last_served) WHERE state='pending';
CREATE INDEX tron_receipt_jobs_unresolved ON huetix_m0.tron_receipt_jobs(method,recipient_hex,first_seen) WHERE state='pending';
CREATE TABLE huetix_m0.tron_inbox (
 network text NOT NULL CHECK(network='tron-mainnet'), tx_id text NOT NULL CHECK(tx_id ~ '^[0-9a-f]{64}$'),
 event_kind text NOT NULL, event_index integer NOT NULL CHECK(event_index>=0), method text NOT NULL,
 recipient_hex text NOT NULL, sender_hex text NOT NULL CHECK(sender_hex ~ '^41[0-9a-f]{40}$' AND sender_hex<>recipient_hex),
 amount_raw numeric NOT NULL CHECK(amount_raw>0 AND amount_raw=trunc(amount_raw) AND amount_raw<2::numeric^256),
 block_number bigint NOT NULL CHECK(block_number>0), block_id text NOT NULL CHECK(block_id ~ '^[0-9a-f]{64}$'),
 block_time_ms bigint NOT NULL CHECK(block_time_ms>0), source_profile text NOT NULL CHECK(source_profile='trongrid-account-solidified-v1'),
 PRIMARY KEY(network,tx_id,event_kind,event_index),
 CHECK ((method='usdt.trc20' AND event_kind='trc20_log') OR (method='tron.trx' AND event_kind='native_transfer' AND event_index=0 AND amount_raw<=9223372036854775807)),
 FOREIGN KEY(method,recipient_hex,tx_id) REFERENCES huetix_m0.tron_receipt_jobs
);
CREATE TABLE huetix_m0.tron_scan_incidents (
 method text NOT NULL,recipient_hex text NOT NULL,tx_id text NOT NULL,reason text NOT NULL,
 discovered_at timestamptz NOT NULL DEFAULT clock_timestamp(),PRIMARY KEY(method,recipient_hex,tx_id,reason),
 FOREIGN KEY(method,recipient_hex) REFERENCES huetix_m0.tron_scan_watch
);

-- Shared across both methods and all watches using this one provider. Preserve
-- throttle across restart; a failed index call is not a clean empty response.
CREATE TABLE huetix_m0.tron_scan_health(
 singleton boolean PRIMARY KEY CHECK(singleton), head_height bigint NOT NULL DEFAULT 0, head_id text NOT NULL DEFAULT '',
 head_ms bigint NOT NULL DEFAULT 0, checked_at timestamptz, last_error text NOT NULL DEFAULT '',
 retry_at timestamptz NOT NULL DEFAULT '-infinity', held boolean NOT NULL DEFAULT false
);
INSERT INTO huetix_m0.tron_scan_health(singleton) VALUES (true);
