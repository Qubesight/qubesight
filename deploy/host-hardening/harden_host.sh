set -u
log() { echo "[$(date +%H:%M:%S)] $*"; }

log "1) swap: 2 GiB -> +8 GiB (yavaslasin ama devam etsin)"
if ! swapon --show | grep -q "/swapfile2"; then
  fallocate -l 8G /swapfile2 && chmod 600 /swapfile2 && mkswap /swapfile2 >/dev/null && swapon -p 10 /swapfile2
  grep -q "/swapfile2" /etc/fstab || echo "/swapfile2 none swap defaults,pri=10 0 0" >> /etc/fstab
fi
swapon --show

log "2) cekirdek: bellek rezervi (ag/ssh tahsisleri tikanmasin)"
cat > /etc/sysctl.d/90-qubesight-memory.conf <<'EOF'
# Under memory pressure the kernel keeps a 512 MiB free reserve: SSH, Tailscale and the network stack
# do not wait for allocation. Swappiness is moderate: pages are taken first from the cache, then from swap.
vm.min_free_kbytes = 524288
vm.swappiness = 30
EOF
sysctl --system >/dev/null 2>&1
sysctl vm.min_free_kbytes vm.swappiness

log "3) tailscaled ve podman: OOM killer'in son secenegi olsun"
for svc in tailscaled; do
  mkdir -p /etc/systemd/system/${svc}.service.d
  printf "[Service]\nOOMScoreAdjust=-900\n" > /etc/systemd/system/${svc}.service.d/oom.conf
done
systemctl daemon-reload
# Take effect immediately without a restart (so the connection is not cut); the persistent setting is via the drop-in.
for p in tailscaled; do pid=$(pgrep -o -x $p); echo -900 > /proc/$pid/oom_score_adj; done
for p in sshd tailscaled; do pid=$(pgrep -o -x $p); echo "$p oom_score_adj=$(cat /proc/$pid/oom_score_adj)"; done

log "4) konteyner bellek citleri (cgroup: tavana yaklasinca yavaslar, tum makineyi etkilemez)"
# memory-swap = total of memory + swap
podman update --memory 16g --memory-swap 20g qubesight_clickhouse 2>&1 | tail -1
podman update --memory 6g  --memory-swap 8g  qubesight_worker 2>&1 | tail -1
podman update --memory 4g  --memory-swap 6g  qubesight_restore_mysql 2>&1 | tail -1
podman update --memory 2g  --memory-swap 3g  qubesight_metadata_db 2>&1 | tail -1
podman update --memory 2g  --memory-swap 3g  qubesight_minio 2>&1 | tail -1
for c in $(podman ps --format "{{.Names}}"); do
  echo "$c mem=$(podman inspect $c --format '{{.HostConfig.Memory}}') swap=$(podman inspect $c --format '{{.HostConfig.MemorySwap}}') restart=$(podman inspect $c --format '{{.HostConfig.RestartPolicy.Name}}')"
done
free -m | sed -n 1,3p
