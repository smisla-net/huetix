-- Fresh installations only. Manual policies and their grants do not
-- change. Project owners can bind a callback and set limits, never a price.
INSERT INTO huetix_utxo.chains(method, network) VALUES
 ('bitcoin.btc','bitcoin:main'), ('litecoin.ltc','litecoin:main');

CREATE TABLE huetix_utxo.auto_policy (
 network text NOT NULL, project_id text NOT NULL, address text NOT NULL, script text NOT NULL,
 callback_version bigint, minimum bigint NOT NULL CHECK(minimum>=294),
 maximum bigint NOT NULL CHECK(maximum BETWEEN minimum AND 8400000000000000),
 CHECK(network<>'bitcoin:main' OR maximum<=2100000000000000),
 depth integer NOT NULL CHECK(depth BETWEEN 2 AND 144),
 enabled boolean NOT NULL CHECK(NOT enabled OR callback_version IS NOT NULL),
 revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991),
 PRIMARY KEY(network,project_id),
 FOREIGN KEY(network,project_id,address,script) REFERENCES huetix_utxo.receivers(network,project_id,address,script),
 FOREIGN KEY(project_id,callback_version) REFERENCES huetix_m0.callback_versions(project_id,version)
);
CREATE TRIGGER auto_policy_project BEFORE INSERT OR UPDATE OR DELETE ON huetix_utxo.auto_policy
 FOR EACH ROW EXECUTE FUNCTION huetix_utxo.lock_policy_project();

ALTER TABLE huetix_utxo.invoices ADD COLUMN market_source text NOT NULL
 CHECK((method='bitcoin.btc' AND market_source IN ('coinbase-exchange-btc-usd-ticker-v1','kraken-spot-btc-usd-v1'))
    OR (method='litecoin.ltc' AND market_source IN ('coinbase-exchange-ltc-usd-ticker-v1','kraken-spot-ltc-usd-v1')));
GRANT SELECT,INSERT,UPDATE(callback_version,minimum,maximum,depth,enabled,revision)
 ON huetix_utxo.auto_policy TO huetix_runtime;
