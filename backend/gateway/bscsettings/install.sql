-- Fresh installation. The migration history stays immutable.
CREATE SCHEMA huetix_coss;
REVOKE ALL ON SCHEMA huetix_coss FROM PUBLIC;
CREATE TABLE huetix_coss.bsc (
 singleton boolean PRIMARY KEY CHECK(singleton),
 revision bigint NOT NULL DEFAULT 0 CHECK(revision BETWEEN 0 AND 9007199254740991),
 generation bigint NOT NULL DEFAULT 0 CHECK(generation BETWEEN 0 AND revision),
 source_id uuid NOT NULL DEFAULT gen_random_uuid(),
 encrypted_rpc bytea CHECK(octet_length(encrypted_rpc) BETWEEN 29 AND 2076)
);
INSERT INTO huetix_coss.bsc(singleton) VALUES(true);

CREATE TABLE huetix_coss.bsc_methods (
 project_id text PRIMARY KEY REFERENCES huetix_m0.projects(id),
 usdt boolean NOT NULL DEFAULT true,
 usdc_address text, usdc_version bigint,
 bnb_address text, bnb_version bigint,
 bnb_enabled boolean NOT NULL DEFAULT false,
 CHECK((usdc_address IS NULL)=(usdc_version IS NULL)),
 CHECK((bnb_address IS NULL)=(bnb_version IS NULL)),
 CHECK(NOT bnb_enabled OR bnb_address IS NOT NULL),
 UNIQUE(project_id,bnb_address),
 FOREIGN KEY(project_id,usdc_address) REFERENCES huetix_m0.recipients(project_id,address),
 FOREIGN KEY(project_id,usdc_version) REFERENCES huetix_m0.callback_versions(project_id,version),
 FOREIGN KEY(project_id,bnb_address) REFERENCES huetix_m0.recipients(project_id,address),
 FOREIGN KEY(project_id,bnb_version) REFERENCES huetix_m0.callback_versions(project_id,version)
);
-- A project keeps its qualified address and every frozen callback version.
ALTER TABLE huetix_m0.bnb_gross_pilot
 DROP CONSTRAINT bnb_gross_pilot_pkey,
 ADD PRIMARY KEY(project_id,callback_version),
 ADD FOREIGN KEY(project_id,recipient) REFERENCES huetix_coss.bsc_methods(project_id,bnb_address);

GRANT USAGE ON SCHEMA huetix_coss TO huetix_runtime;
GRANT SELECT, UPDATE(revision,generation,encrypted_rpc) ON huetix_coss.bsc TO huetix_runtime;
GRANT SELECT, INSERT, UPDATE(usdt,usdc_address,usdc_version,bnb_address,bnb_version,bnb_enabled)
 ON huetix_coss.bsc_methods TO huetix_runtime;
