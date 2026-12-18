#!/usr/bin/env bash
# Completely removes QubeSight from the installation in this directory (for install-remove cycles in test environments):
#   - ALL containers of this installation (side-by-side copies started by patches included), networks and named volumes (PostgreSQL metadata,
#     backups, secrets, front gateway certificate, update service state, restore MySQL),
#   - the data directories in this directory: clickhouse_data, clickhouse_cold, redpanda_data, minio_data, archive_drop, .vector (the installation data there too
#     if QUBESIGHT_DATA_DIR was given),
#   - generated configuration: .env, the generated files in secrets/, the docker-compose.override.yml install.sh wrote for podman.
# The source code (this repository) is not deleted; afterwards it can be installed from scratch with ./install.sh or ./setup.sh. It touches only the resources
# of the project name in .env (COMPOSE_PROJECT_NAME); it does not touch other projects on the same machine.
#
# Usage: ./uninstall.sh [--yes] [--keep-data] [--keep-config] [--images]
#   --yes          Delete without asking for confirmation (for automation)
#   --keep-data    Keep the data: only containers and networks are removed (volumes and data directories stay). The location of the preserved data
#                  is written to the .qs-install-state file (it stays even if .env is deleted); the next full ./uninstall.sh finds it and deletes it with the same confirmation.
# If install.sh enabled podman-restart.service (start at boot on Podman) itself, removal disables it; if it was already on it is not touched.
#   --keep-config  .env and secrets/ are kept (to reinstall with the same passwords)
#   --messages tr|en  Language of the messages (default en; QS_INSTALL_LANG=tr|en does the same)
#   --images       Also delete the QubeSight images (qubesight/control-plane, worker, ui, gateway, updater); third-party images stay
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
ROOT="$(pwd -P)"

# Message language: --messages tr|en, else QS_INSTALL_LANG, else English (the server locale does not matter). Pre-scanned so that argument errors use it too.
QS_MSG_LANG="${QS_INSTALL_LANG:-en}"
case "$QS_MSG_LANG" in tr|en) ;; *) QS_MSG_LANG=en ;; esac
_prev=""
for a in "$@"; do
  case "$_prev" in --messages) QS_MSG_LANG="$a" ;; esac
  case "$a" in --messages=*) QS_MSG_LANG="${a#--messages=}" ;; esac
  _prev="$a"
done
# L TURKISH ENGLISH: prints the text in the selected language (same convention as the Go code's L(tr, en)).
L() { if [ "$QS_MSG_LANG" = tr ]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }
case "$QS_MSG_LANG" in tr|en) ;; *) printf '[error] Invalid --messages value: %s (use tr or en)\n' "$QS_MSG_LANG" >&2; exit 2 ;; esac

YES=0; KEEP_DATA=0; KEEP_CONFIG=0; IMAGES=0
while [ $# -gt 0 ]; do
  a="$1"; shift
  case "$a" in
    --messages) [ $# -gt 0 ] || { printf '[error] --messages needs a value (tr or en)\n' >&2; exit 2; }; shift ;;
    --messages=*) ;;
    --yes|-y) YES=1 ;;
    --keep-data) KEEP_DATA=1 ;;
    --keep-config) KEEP_CONFIG=1 ;;
    --images) IMAGES=1 ;;
    -h|--help) awk 'NR>1 && /^set -uo/ {exit} NR>1 {sub(/^# ?/, ""); print}' "$0"; exit 0 ;;
    *) printf '%s\n' "$(L "Bilinmeyen seçenek: $a (./uninstall.sh --help)" "Unknown option: $a (./uninstall.sh --help)")" >&2; exit 2 ;;
  esac
done

info() { printf '[%s] %s\n' "$(L "kaldırma" "uninstall")" "$*"; }
# Helper image for deleting files the host user may not remove (root-owned bind mounts): the data-init image of this installation (alpine:3.25.0 since 2.0.141, alpine:3.24.4 in its release candidates,
# alpine:3.20 before), whichever is on the server, so that an offline server never needs a pull for it.
helper_image() { local i; for i in alpine:3.25.0 alpine:3.24.4 alpine:3.20; do if docker image inspect "$i" >/dev/null 2>&1; then printf '%s' "$i"; return; fi; done; printf 'alpine:3.25.0'; }
fail() { printf '[%s] %s\n' "$(L "hata" "error")" "$*" >&2; exit 1; }
env_get() { [ -f .env ] && grep -E "^$1=" .env | tail -1 | cut -d= -f2- | sed -e 's/^"//' -e 's/"$//' || true; }
# Installation state file (same name as install.sh): it stays even if .env is deleted. --keep-data writes the location of the preserved data (project name, data directory, volume
# paths) here; the next full removal reads them if .env is absent (2.0.138 EC2 P2). If install.sh enabled podman-restart.service itself
# it marks that here; removal turns the service off only in that case (the server returns to its state before the installation, P1).
STATE_FILE=".qs-install-state"
KEPT_KEYS="COMPOSE_PROJECT_NAME QUBESIGHT_DATA_DIR CLICKHOUSE_COLD_DIR QUBESIGHT_COLD_MODE QUBESIGHT_VOL_VECTOR QUBESIGHT_VOL_PGDATA QUBESIGHT_VOL_BACKUPS QUBESIGHT_VOL_MODELS QUBESIGHT_VOL_RESTORE_MYSQL QUBESIGHT_VOL_RESTORE_SCRATCH"
state_get() { [ -f "$STATE_FILE" ] && grep -E "^$1=" "$STATE_FILE" | tail -1 | cut -d= -f2- || true; }
state_put() { # state_put KEY VALUE (an empty value deletes the key); the file is deleted if it ends up empty
  local tmp="$STATE_FILE.tmp.$$"
  { [ -f "$STATE_FILE" ] && grep -vE "^$1=" "$STATE_FILE" || true; [ -z "$2" ] || printf '%s=%s\n' "$1" "$2"; } > "$tmp" && chmod 600 "$tmp" && mv "$tmp" "$STATE_FILE"
  [ -s "$STATE_FILE" ] || rm -f "$STATE_FILE"
}
# cfg_get: first .env, otherwise the state file (the record of a previous --keep-data).
cfg_get() { local v; v="$(env_get "$1")"; [ -n "$v" ] || v="$(state_get "$1")"; printf '%s' "$v"; }

command -v docker >/dev/null 2>&1 || fail "$(L "docker bulunamadı." "docker not found.")"
[ -f docker-compose.yml ] || fail "$(L "docker-compose.yml yok: betiği QubeSight dizininden çalıştırın." "docker-compose.yml is missing: run the script from the QubeSight directory.")"
PROJECT="$(cfg_get COMPOSE_PROJECT_NAME)"; PROJECT="${PROJECT:-qubesight}"
case "$PROJECT" in *[!a-z0-9_-]*|'') fail "$(L "Geçersiz proje adı: '$PROJECT'" "Invalid project name: '$PROJECT'")" ;; esac
if [ ! -f .env ]; then
  if [ -n "$(state_get COMPOSE_PROJECT_NAME)" ]; then info "$(L ".env yok; proje adı ve veri yerleri önceki --keep-data kaldırmasının kaydından ($STATE_FILE) okundu." ".env is missing; the project name and data locations were read from the record of the previous --keep-data removal ($STATE_FILE).")"
  else info "$(L "Uyarı: .env yok; varsayılan proje adı '$PROJECT' kullanılacak." "Warning: .env is missing; the default project name '$PROJECT' will be used.")"; fi
fi

# Data directories to delete: only those inside THIS directory (if CLICKHOUSE_COLD_DIR points to another disk it is not touched).
DATA_DIRS=(clickhouse_data redpanda_data minio_data archive_drop .vector)
COLD="$(cfg_get CLICKHOUSE_COLD_DIR)"; COLD="${COLD:-./clickhouse_cold}"
COLD_ABS="$(cd "$(dirname "$COLD")" 2>/dev/null && printf '%s/%s' "$(pwd -P)" "$(basename "$COLD")")"
# Data directory (QUBESIGHT_DATA_DIR; install.sh --data-dir): the subdirectories the installation opened in this directory and the QUBESIGHT_VOL_* paths are deleted; the directory
# itself is removed only if it ends up empty (other files on the same disk are not touched).
# Both the data directory in .env and the one in the record of a previous --keep-data (if different) count: the directory in the record cannot be found otherwise because .env was deleted.
DATA_ROOTS=()
DATA_PATHS=()
add_data_root() { # add_data_root ROOT READER(env_get|state_get)
  local r="$1" get="$2" x d k v
  case "$r" in /?*) ;; *) return 0 ;; esac
  for x in ${DATA_ROOTS[@]+"${DATA_ROOTS[@]}"}; do [ "$x" = "$r" ] && return 0; done
  DATA_ROOTS+=("$r")
  for d in clickhouse_data redpanda_data minio_data archive_drop clickhouse_cold; do DATA_PATHS+=("$r/$d"); done
  for k in QUBESIGHT_VOL_VECTOR QUBESIGHT_VOL_PGDATA QUBESIGHT_VOL_BACKUPS QUBESIGHT_VOL_MODELS QUBESIGHT_VOL_RESTORE_MYSQL QUBESIGHT_VOL_RESTORE_SCRATCH; do
    v="$("$get" "$k")"; case "$v" in /?*) DATA_PATHS+=("$v") ;; esac
  done
}
add_data_root "$(env_get QUBESIGHT_DATA_DIR)" env_get
add_data_root "$(state_get QUBESIGHT_DATA_DIR)" state_get
DATA_ROOT="${DATA_ROOTS[0]:-}"
EXTERNAL_COLD=""
cold_in_data_root=0
for r in ${DATA_ROOTS[@]+"${DATA_ROOTS[@]}"}; do case "$COLD_ABS" in "$r"/*) cold_in_data_root=1 ;; esac; done
case "$COLD_ABS" in
  "$ROOT"/*) DATA_DIRS+=("${COLD_ABS#"$ROOT"/}") ;;
  *) [ "$cold_in_data_root" = 1 ] || [ -z "$COLD_ABS" ] || EXTERNAL_COLD="$COLD_ABS" ;;
esac

echo "$(L "Bu işlem '$PROJECT' kurulumunu ($ROOT) kaldırır:" "This will remove the '$PROJECT' installation ($ROOT):")"
echo "$(L "  - tüm konteynerler ve ağlar" "  - all containers and networks")"
if [ "$KEEP_DATA" = 0 ]; then
  echo "$(L "  - TÜM VERİLER: PostgreSQL metadata, yedekler, ClickHouse/Redpanda verisi (${DATA_DIRS[*]}), gizli değer birimleri" "  - ALL DATA: PostgreSQL metadata, backups, ClickHouse/Redpanda data (${DATA_DIRS[*]}), secret volumes")"
  [ -n "$DATA_ROOT" ] && echo "$(L "  - veri dizini ${DATA_ROOTS[*]} içindeki kurulum verisi: ${DATA_PATHS[*]}" "  - installation data in the data directory ${DATA_ROOTS[*]}: ${DATA_PATHS[*]}")"
  [ -d cluster_data ] && echo "$(L "  - cluster_data (küme Keeper/etcd verisi): silinmez, cluster_data.uninstalled-<zaman> adıyla kenara alınır" "  - cluster_data (cluster Keeper/etcd data): not deleted, set aside as cluster_data.uninstalled-<time>")"
  [ -n "${EXTERNAL_COLD:-}" ] && echo "$(L "  (dizin dışındaki soğuk katman $EXTERNAL_COLD SİLİNMEZ; isterseniz elle silin)" "  (the cold store outside the directory, $EXTERNAL_COLD, is NOT deleted; delete it by hand if you want)")"
  # Local cold store: Object Lock prevents deletion from inside MinIO, not the directory on disk; therefore it is stated explicitly.
  [ "$(cfg_get QUBESIGHT_COLD_MODE)" = local ] && echo "$(L "  - minio_data: yerel soğuk depodaki KİLİTLİ (Object Lock) arşiv de silinir; geri getirilemez" "  - minio_data: the LOCKED (Object Lock) archive in the local cold store is deleted too; it cannot be recovered")"
else
  echo "$(L "  (veriler korunur: --keep-data)" "  (data is kept: --keep-data)")"
fi
[ "$KEEP_CONFIG" = 0 ] && echo "$(L "  - .env, secrets/ içindeki üretilmiş dosyalar, install.sh'ın yazdığı docker-compose.override.yml" "  - .env, the generated files in secrets/, the docker-compose.override.yml written by install.sh")"
[ "$IMAGES" = 1 ] && echo "$(L "  - QubeSight imajları (qubesight/*)" "  - QubeSight images (qubesight/*)")"
if [ "$YES" = 0 ]; then
  { : < /dev/tty; } 2>/dev/null || fail "$(L "Onay için terminal yok: --yes ile çalıştırın." "No terminal for confirmation: run with --yes.")"
  printf "%s" "$(L "Devam etmek için proje adını yazın ($PROJECT): " "To continue, type the project name ($PROJECT): ")" > /dev/tty
  read -r answer < /dev/tty || answer=""
  [ "$answer" = "$PROJECT" ] || fail "$(L "Onaylanmadı; hiçbir şey silinmedi." "Not confirmed; nothing was deleted.")"
fi

# 1) Containers, networks (and volumes if requested). All profiles are included so that the leftovers of disabled profiles go too; the side-by-side
#    copies started by patches belong to the same project and are removed with --remove-orphans.
DOWN=(down --remove-orphans --timeout 20)
[ "$KEEP_DATA" = 0 ] && DOWN+=(-v)
info "$(L "Konteynerler kaldırılıyor..." "Removing containers...")"
COMPOSE_PROFILES="restore,updater,minio" docker compose -p "$PROJECT" "${DOWN[@]}" \
  || info "$(L "docker compose down tamamlanamadı (.env eksik olabilir); kalanlar proje etiketiyle kaldırılıyor." "docker compose down did not complete (.env may be missing); removing the rest by project label.")"
# Containers/volumes/networks labelled with this project that Compose does not know about (e.g. a copy of an interrupted patch) must not remain.
left="$(docker ps -aq --filter "label=com.docker.compose.project=$PROJECT" 2>/dev/null)"
[ -n "$left" ] && docker rm -f $left >/dev/null 2>&1
if [ "$KEEP_DATA" = 0 ]; then
  vols="$(docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT" 2>/dev/null)"
  [ -n "$vols" ] && docker volume rm -f $vols >/dev/null 2>&1
fi
nets="$(docker network ls -q --filter "label=com.docker.compose.project=$PROJECT" 2>/dev/null)"
[ -n "$nets" ] && docker network rm $nets >/dev/null 2>&1
# Log ingest virtual IP (install.sh --vip or Join cluster): runs outside compose; when it stops it takes the address back from the interface.
if docker inspect qs-keepalived >/dev/null 2>&1; then
  info "$(L "Sanal IP konteyneri (qs-keepalived) kaldırılıyor" "Removing the virtual IP container (qs-keepalived)")"
  docker stop -t 10 qs-keepalived >/dev/null 2>&1 || true   # it stops cleanly: takes the address back from the interface
  docker rm -f qs-keepalived >/dev/null 2>&1 || true
  [ "$KEEP_CONFIG" = 1 ] || rm -rf /srv/qs-keepalived 2>/dev/null || true
fi
# The egress IP of outside connections (Cluster -> qubesight-egress service): when it stops it removes the iptables/route rules.
if [ -x /usr/local/sbin/qubesight-egress ]; then
  info "$(L "Çıkış IP servisi (qubesight-egress) kaldırılıyor" "Removing the egress IP service (qubesight-egress)")"
  systemctl disable --now qubesight-egress >/dev/null 2>&1 || true
  /usr/local/sbin/qubesight-egress cleanup >/dev/null 2>&1 || true
  rm -f /usr/local/sbin/qubesight-egress /etc/systemd/system/qubesight-egress.service /etc/qubesight/egress.conf
  systemctl daemon-reload >/dev/null 2>&1 || true
fi

# The product's cluster SSH key (comment qubesight-cluster; added by install.sh --cluster-enroll / --cluster-ssh-user or "Add cluster node"): so that after the installation
# is gone no line that grants root login remains on the server (SEC-05 #4). Only key lines whose comment is exactly qubesight-cluster are deleted; other
# lines are not touched. With --keep-config/--keep-data (the same installation will return) it stays.
if [ "$KEEP_CONFIG" = 0 ] && [ "$KEEP_DATA" = 0 ]; then
  while IFS=: read -r _u _ _uid _ _ _home _; do
    [ "$_uid" = 0 ] || [ "$_uid" -ge 1000 ] 2>/dev/null || continue
    _f="$_home/.ssh/authorized_keys"
    [ -f "$_f" ] && grep -Eq '^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)) [A-Za-z0-9+/]+={0,3} qubesight-cluster$' "$_f" 2>/dev/null || continue
    info "$(L "Ürünün küme SSH anahtarı siliniyor: $_u ($_f)" "Removing the product's cluster SSH key: $_u ($_f)")"
    { grep -Ev '^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)) [A-Za-z0-9+/]+={0,3} qubesight-cluster$' "$_f" > "$_f.qs-tmp" || true; } \
      && cat "$_f.qs-tmp" > "$_f" && rm -f "$_f.qs-tmp" || info "$(L "Silinemedi: $_f" "Could not delete: $_f")"
  # QS_TEST_PASSWD_FILE: for tests only (a fake account list); if not given the system's accounts are read.
  done < <(if [ -n "${QS_TEST_PASSWD_FILE:-}" ]; then cat "$QS_TEST_PASSWD_FILE"; else getent passwd 2>/dev/null || cat /etc/passwd; fi)
fi

# 2) The data directories in this directory (deleted with a helper container if necessary because the containers write as root).
if [ "$KEEP_DATA" = 0 ]; then
  for d in "${DATA_DIRS[@]}"; do
    [ -e "$ROOT/$d" ] || continue
    case "$d" in ''|.|..|/*|*..*) continue ;; esac
    info "$(L "Siliniyor: $d" "Deleting: $d")"
    rm -rf -- "${ROOT:?}/$d" 2>/dev/null || docker run --rm -v "$ROOT:/w" "$(helper_image)" rm -rf -- "/w/$d" >/dev/null 2>&1 || info "$(L "Silinemedi: $d (izin?)" "Could not delete: $d (permission?)")"
  done
fi

# Cluster data (first node transition: cluster_data/keeper, cluster_data/etcd). It is not deleted, it is set aside under a timestamped name: so that the old Keeper log
# does not mix into a first node or a cluster reinstalled in this directory (2.0.107 lab incident); if not needed the administrator deletes it by hand.
if [ "$KEEP_DATA" = 0 ] && [ -d "$ROOT/cluster_data" ] && [ -n "$(ls -A "$ROOT/cluster_data" 2>/dev/null)" ]; then
  aside="$ROOT/cluster_data.uninstalled-$(date -u +%Y%m%dT%H%M%SZ)"
  if mv -- "$ROOT/cluster_data" "$aside" 2>/dev/null; then
    info "$(L "Küme verisi (Keeper/etcd) kenara alındı: $aside (yeni kuruluma karışmaz; gerekmiyorsa elle silin)" "Cluster data (Keeper/etcd) set aside: $aside (it will not mix into a new installation; delete it by hand if not needed)")"
  else
    info "$(L "Uyarı: cluster_data kenara alınamadı (izin?): yeniden kurmadan önce elle taşıyın ya da silin" "Warning: could not set cluster_data aside (permission?): move or delete it by hand before reinstalling")"
  fi
fi
# The wizard node layout (a node/witness installed with Join cluster): this script does not touch it; it warns if the previous cluster's Keeper data is still there.
NODE_DATA="${QUBESIGHT_NODE_DATA_DIR:-/srv/qubesight-node}"
if [ -d "$NODE_DATA/keeper" ] && [ -n "$(ls -A "$NODE_DATA/keeper" 2>/dev/null)" ]; then
  info "$(L "Uyarı: $NODE_DATA/keeper önceki bir kümenin Keeper verisini taşıyor. Bu sunucu yeniden kümeye katılırken ürün onu kenara alır;" "Warning: $NODE_DATA/keeper holds the Keeper data of a previous cluster. When this server joins a cluster again the product sets it aside;")"
  info "$(L "        sunucu artık kullanılmayacaksa $NODE_DATA dizinini elle silin." "        if the server will no longer be used, delete the $NODE_DATA directory by hand.")"
fi

if [ "$KEEP_DATA" = 0 ] && [ -n "$DATA_ROOT" ]; then
  for d in "${DATA_PATHS[@]}"; do
    [ -e "$d" ] || continue
    case "$d" in /|*..*) continue ;; esac
    info "$(L "Siliniyor: $d" "Deleting: $d")"
    rm -rf -- "$d" 2>/dev/null || info "$(L "Silinemedi: $d (izin?)" "Could not delete: $d (permission?)")"
  done
  for r in "${DATA_ROOTS[@]}"; do
    if rmdir "$r" 2>/dev/null; then info "$(L "Veri dizini kaldırıldı: $r" "Data directory removed: $r")"
    elif [ -d "$r" ]; then info "$(L "Veri dizini $r boş değil (kurulumun olmayan dosyalar var); dizin kaldı" "Data directory $r is not empty (it has files that are not part of the installation); the directory was kept")"; fi
  done
fi
# Podman boot service: turned off only if install.sh turned it on (marked in the state file); if the user turned it on themselves it is not touched.
if [ "$(state_get QS_PODMAN_RESTART_ENABLED_BY_INSTALLER)" = 1 ]; then
  if command -v systemctl >/dev/null 2>&1 && systemctl disable podman-restart.service >/dev/null 2>&1; then
    info "$(L "podman-restart.service kapatıldı (kurulum açmıştı; sunucu kurulumdan önceki hâline döndü)" "podman-restart.service turned off (the installation had turned it on; the server is back to its state before the installation)")"
    state_put QS_PODMAN_RESTART_ENABLED_BY_INSTALLER ""
  else
    info "$(L "Uyarı: podman-restart.service kapatılamadı (kurulum açmıştı). Elle: sudo systemctl disable podman-restart.service" "Warning: could not turn off podman-restart.service (the installation had turned it on). By hand: sudo systemctl disable podman-restart.service")"
  fi
fi
# 2.0.141: the boot units install.sh wrote for podman: qubesight-podman-start@<project>, which starts the product containers, and the CNI hairpin
# service + timer. They are meaningless once the containers are removed; they are deleted on every removal (including --keep-data/--keep-config) and rewritten on reinstall.
QS_SBIN_DIR="${QS_SBIN_DIR:-/usr/local/sbin}"; QS_UNIT_DIR="${QS_SYSTEMD_DIR:-/etc/systemd/system}"
if command -v systemctl >/dev/null 2>&1; then
  [ ! -e "$QS_UNIT_DIR/qubesight-podman-start@.service" ] || systemctl disable "qubesight-podman-start@$PROJECT.service" >/dev/null 2>&1 || true
  [ ! -e "$QS_UNIT_DIR/qubesight-cni-hairpin.service" ] || systemctl disable --now qubesight-cni-hairpin.timer qubesight-cni-hairpin.service >/dev/null 2>&1 || true
fi
# The template and the script are deleted if no other project's enabled instance remains.
if ! ls "$QS_UNIT_DIR"/*.wants/qubesight-podman-start@*.service >/dev/null 2>&1; then
  if [ -e "$QS_UNIT_DIR/qubesight-podman-start@.service" ] || [ -e "$QS_SBIN_DIR/qubesight-podman-start" ]; then
    rm -rf "$QS_UNIT_DIR/qubesight-podman-start@.service" "$QS_UNIT_DIR/qubesight-podman-start@.service.d" "$QS_SBIN_DIR/qubesight-podman-start"
    info "$(L "qubesight-podman-start@.service kaldırıldı (kurulum yazmıştı)" "qubesight-podman-start@.service removed (the installation had written it)")"
  fi
fi
if [ -e "$QS_UNIT_DIR/qubesight-cni-hairpin.service" ] || [ -e "$QS_SBIN_DIR/qubesight-cni-hairpin" ]; then
  rm -f "$QS_UNIT_DIR/qubesight-cni-hairpin.service" "$QS_UNIT_DIR/qubesight-cni-hairpin.timer" "$QS_SBIN_DIR/qubesight-cni-hairpin"
  info "$(L "qubesight-cni-hairpin servisi ve zamanlayıcısı kaldırıldı (kurulum yazmıştı; iptables kuralları yeniden başlatmada kalkar)" "qubesight-cni-hairpin service and timer removed (the installation had written them; the iptables rules go away on restart)")"
fi
command -v systemctl >/dev/null 2>&1 && systemctl daemon-reload >/dev/null 2>&1 || true
# The boot-order settings install.sh wrote for the data disk (so that the container engine does not start before the data disk is mounted).
if [ "$KEEP_CONFIG" = 0 ] && ls "$QS_UNIT_DIR"/*.service.d/50-qubesight-data.conf >/dev/null 2>&1; then
  rm -f "$QS_UNIT_DIR"/*.service.d/50-qubesight-data.conf && systemctl daemon-reload >/dev/null 2>&1 || true
fi

# The location of the preserved data: if .env will be deleted (no --keep-config) it is written to the record; the next full removal finds it. On a full removal the record is deleted.
if [ "$KEEP_DATA" = 1 ]; then
  if [ -f .env ]; then
    for k in $KEPT_KEYS; do
      v="$(env_get "$k")"
      [ "$k" != COMPOSE_PROJECT_NAME ] || v="$PROJECT"
      state_put "$k" "$v"
    done
  fi
else
  for k in $KEPT_KEYS; do state_put "$k" ""; done
fi

# 3) Generated configuration
if [ "$KEEP_CONFIG" = 0 ]; then
  [ -f .env ] && { info "$(L "Siliniyor: .env" "Deleting: .env")"; rm -f -- "$ROOT/.env"; }
  rm -f -- "$ROOT/.qs-bundle-images"
  rm -f -- "$ROOT/.qs-new-install" "$ROOT/README-DO-NOT-DELETE.txt"
  if [ -d secrets ]; then
    info "$(L "Siliniyor: secrets/ içindeki üretilmiş dosyalar" "Deleting: the generated files in secrets/")"
    find "$ROOT/secrets" -mindepth 1 ! -name .gitkeep -exec rm -rf -- {} + 2>/dev/null \
      || docker run --rm -v "$ROOT/secrets:/s" "$(helper_image)" find /s -mindepth 1 ! -name .gitkeep -exec rm -rf -- {} + >/dev/null 2>&1 || true
  fi
  if [ -f docker-compose.override.yml ] && grep -q "qubesight:podman-cni" docker-compose.override.yml; then
    info "$(L "Siliniyor: docker-compose.override.yml (install.sh'ın yazdığı)" "Deleting: docker-compose.override.yml (the one install.sh wrote)")"; rm -f -- "$ROOT/docker-compose.override.yml"
  fi
fi

# 4) Images
if [ "$IMAGES" = 1 ]; then
  imgs="$(docker images --format '{{.Repository}}:{{.Tag}}' 2>/dev/null | grep -E '^(docker\.io/|localhost/)?qubesight/(control-plane|worker|ui|gateway|updater):' || true)"
  if [ -n "$imgs" ]; then info "$(L "QubeSight imajları siliniyor" "Deleting the QubeSight images")"; docker rmi -f $imgs >/dev/null 2>&1 || true; fi
fi

if [ "$KEEP_DATA" = 1 ]; then
  info "$(L "Veriler korundu:" "Data was kept:")"
  kept_vols="$(docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT" 2>/dev/null | tr '\n' ' ')"
  [ -z "$kept_vols" ] || info "$(L "  - konteyner motorunun birimleri: $kept_vols" "  - container engine volumes: $kept_vols")"
  for d in "${DATA_DIRS[@]}"; do [ -e "$ROOT/$d" ] && info "  - $ROOT/$d"; done
  for d in ${DATA_PATHS[@]+"${DATA_PATHS[@]}"}; do [ -e "$d" ] && info "  - $d"; done
  [ -z "$EXTERNAL_COLD" ] || info "$(L "  - soğuk katman (kurulum dizini dışında): $EXTERNAL_COLD" "  - cold store (outside the installation directory): $EXTERNAL_COLD")"
  [ ! -f "$STATE_FILE" ] || info "$(L "  Yerleri $ROOT/$STATE_FILE dosyasında kayıtlı (.env silinse de kalır). Hepsini silmek için: ./uninstall.sh" "  Their locations are recorded in $ROOT/$STATE_FILE (it stays even if .env is deleted). To delete everything: ./uninstall.sh")"
fi
info "$(L "Tamamlandı: '$PROJECT' kaldırıldı. Yeniden kurmak için: ./setup.sh (tarayıcıdan) ya da ./install.sh" "Done: '$PROJECT' was removed. To install again: ./setup.sh (from the browser) or ./install.sh")"
