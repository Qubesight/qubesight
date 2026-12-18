-- QubeSight cluster (027, Enterprise: ha_cluster): the state of node install/removal jobs. It only adds (expand-only).
-- membership: '' (registered only) | member (in the cluster) | detached (removed from the cluster; the software on the server is not deleted).
ALTER TABLE cluster_nodes ADD COLUMN IF NOT EXISTS membership VARCHAR(16) NOT NULL DEFAULT '';
ALTER TABLE cluster_nodes ADD COLUMN IF NOT EXISTS job JSONB NOT NULL DEFAULT '{}'::jsonb;
