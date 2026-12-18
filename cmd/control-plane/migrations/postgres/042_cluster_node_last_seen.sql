-- QubeSight cluster (042, Enterprise: ha_cluster): the moment the node was last seen reachable. It only adds (expand-only).
-- It is written when the cluster map (the view in the UI or the control-plane's two-minute background round) finds the node healthy or partially working;
-- when the node becomes unreachable it is shown as "last seen" in the Cluster nodes table. It stays even if the control-plane restarts.
ALTER TABLE cluster_nodes ADD COLUMN IF NOT EXISTS last_seen_at TIMESTAMPTZ;
