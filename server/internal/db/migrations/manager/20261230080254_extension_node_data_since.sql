-- Which installation the extension's files on computers continue from: the installation itself, or the one whose data
-- was kept and taken back by a compatible reinstall. Files a computer has from an earlier installation were removed by
-- the owner. NULL: the installation was made by a manager that did not record it, so nothing is known.
ALTER TABLE plugins ADD COLUMN node_data_since timestamptz;
ALTER TABLE extension_retained_settings ADD COLUMN node_data_since timestamptz;
