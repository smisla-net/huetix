-- Fixed RUB storage, hard OFF. Only the explicit installed-prefix migration
-- can add it; neither new column can hold any value in this profile.
ALTER TABLE huetix_m0.orders
  ADD COLUMN fixed_fiat_terms_v1 jsonb,
  ADD COLUMN fixed_fiat_callback_version bigint,
  ADD CONSTRAINT m0_fixed_fiat_orders_off_v1 CHECK (
    fixed_fiat_terms_v1 IS NULL AND fixed_fiat_callback_version IS NULL
  );

CREATE TABLE huetix_m0.fixed_fiat_callback_versions (
  project_id text NOT NULL,
  version bigint NOT NULL,
  profile text NOT NULL CHECK (profile='huetix-paid-v2'),
  PRIMARY KEY (project_id,version),
  FOREIGN KEY (project_id,version)
    REFERENCES huetix_m0.callback_versions(project_id,version)
);
REVOKE ALL ON TABLE huetix_m0.fixed_fiat_callback_versions FROM PUBLIC;

-- No pre-existing default grants may turn this into a second settings writer
-- or expose the future binding. The one explicit grant follows in the same
-- migration transaction.
DO $off$
BEGIN
  IF EXISTS (
    SELECT 1
    FROM pg_catalog.pg_class c
    CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) g
    WHERE c.oid='huetix_m0.fixed_fiat_callback_versions'::pg_catalog.regclass
      AND g.grantee<>c.relowner
  ) THEN
    RAISE EXCEPTION 'unexpected fixed fiat callback binding grants';
  END IF;
END
$off$;
