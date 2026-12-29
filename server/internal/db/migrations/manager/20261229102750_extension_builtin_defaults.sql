-- Keep the default uses already available to installations that succeeded a built-in
-- before this migration without proof of ownership. This one-time backfill does not
-- establish ownership of legacy data. Future installations start with no such defaults.
ALTER TABLE plugins ADD COLUMN predates_owner_proof boolean NOT NULL DEFAULT false;

UPDATE plugins SET predates_owner_proof = true WHERE builtin_predecessor AND NOT legacy_data_owner;
