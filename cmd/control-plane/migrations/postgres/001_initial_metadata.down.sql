-- QubeSight Metadata Schema — Down Migration (001 Rollback)

DROP TABLE IF EXISTS metadata_quarantine CASCADE;
DROP TABLE IF EXISTS metadata_checkpoints CASCADE;
DROP TABLE IF EXISTS metadata_assets CASCADE;
DELETE FROM schema_migrations WHERE version = 1;
