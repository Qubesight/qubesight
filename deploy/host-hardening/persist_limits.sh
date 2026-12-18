set -u
cat > /usr/local/sbin/qubesight-limits.sh <<'EOF'
#!/bin/bash
# QubeSight container memory limits: the cgroup slows down when the ceiling is approached; it does not affect the machine.
# memory-swap = total of memory + swap. Applied again at start-up even if the containers are recreated.
set -u
apply() { podman container exists "$1" 2>/dev/null && podman update --memory "$2" --memory-swap "$3" "$1" >/dev/null 2>&1 && echo "limit: $1 $2/$3"; }
apply qubesight_clickhouse    16g 20g
apply qubesight_worker         6g  8g
apply qubesight_restore_mysql  4g  6g
apply qubesight_metadata_db    2g  3g
apply qubesight_minio          2g  3g
EOF
chmod 755 /usr/local/sbin/qubesight-limits.sh
cat > /etc/systemd/system/qubesight-limits.service <<'EOF'
[Unit]
Description=QubeSight container memory limits
After=podman-restart.service network-online.target
Wants=podman-restart.service

[Service]
Type=oneshot
ExecStartPre=/bin/sleep 20
ExecStart=/usr/local/sbin/qubesight-limits.sh
RemainAfterExit=yes

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable qubesight-limits.service 2>&1 | tail -1
cd /opt/qubesight-worker
printf "services:\n  qubesight_worker:\n    image: localhost/qubesight_worker:opt2-20261013\n    mem_limit: 6g\n    memswap_limit: 8g\n    environment:\n      CLICKHOUSE_COMPRESSION: lz4\n      GOMEMLIMIT: 4GiB\n" > compose.limits-20261013.yml
docker-compose -p qubesight-worker -f docker-compose.remote.yml -f compose.core02.yml -f compose.postgres-20261005.yml -f compose.limits-20261013.yml up -d --no-deps qubesight_worker 2>&1 | grep -E "Recreated|Started|Error"
sleep 6
podman ps --format "{{.Names}} {{.Image}} {{.Status}}" | grep worker
podman exec qubesight_worker env | grep -E "GOMEMLIMIT|CLICKHOUSE_COMPRESSION"
cid=$(podman inspect qubesight_worker --format "{{.Id}}"); echo "worker cgroup limit: $(cat /sys/fs/cgroup/memory/machine.slice/libpod-$cid.scope/memory.limit_in_bytes)"
systemctl is-enabled qubesight-limits.service
