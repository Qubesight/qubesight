#!/usr/bin/env bash
# QubeSight kurulum sihirbazını başlatmadan önce ön koşulları denetler ve bulunan sorunları (onayınızla) düzeltir:
#   Node.js ≥ 20 + npm, yarım kalmış/çakışan paket kurulumları (ör. Ubuntu'nun eski nodejs/libnode-dev paketleri), Docker Engine (kurulu,
#   çalışıyor, bu kullanıcının erişimi var) ya da Podman (podman-docker ile), Docker Compose v2. Ardından tarayıcıdan kurulum sihirbazını
#   (npm run setup) başlatır. Otomatik düzeltme Ubuntu/Debian (apt) içindir; diğer sistemlerde ne yapılacağı yazılır. Betik Node.js gerektirmez.
#
# Kullanım: ./setup.sh [--yes] [--check-only] [--lang tr|en] [sihirbaz seçenekleri, ör. --local-only --http --port 3100 --public-host 203.0.113.10]
#   --yes         Düzeltmeleri sormadan uygula
#   --check-only  Yalnızca denetle ve raporla, hiçbir şey değiştirme, sihirbazı başlatma
#   --lang tr|en  İletilerin dili (sihirbaza da geçer). Verilmezse QS_INSTALL_LANG (tr|en), o da yoksa İngilizce (sunucunun yerel ayarı kullanılmaz)
#
# Usage: ./setup.sh [--yes] [--check-only] [--lang tr|en] [wizard options, e.g. --local-only --http --port 3100 --public-host 203.0.113.10]
#   --yes         Apply the fixes without asking
#   --check-only  Check and report only; change nothing and do not start the wizard
#   --lang tr|en  Message language (also passed to the wizard). Default: QS_INSTALL_LANG (tr|en), else English (the server locale is not used)
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

MIN_NODE=20
NODE_SETUP_URL="https://deb.nodesource.com/setup_22.x"
YES=0; CHECK_ONLY=0; ARGS=(); LANG_ARG=""; HELP=0; DOCKER_KIND=""
while [ $# -gt 0 ]; do
  case "$1" in
    --yes|-y) YES=1 ;;
    --check-only) CHECK_ONLY=1 ;;
    --lang) [ $# -ge 2 ] || { printf '%s\n' "--lang tr|en" >&2; exit 2; }; LANG_ARG="$2"; ARGS+=("$1" "$2"); shift ;;
    --lang=*) LANG_ARG="${1#--lang=}"; ARGS+=(--lang "$LANG_ARG") ;;
    -h|--help) HELP=1 ;;
    *) ARGS+=("$1") ;;
  esac
  shift
done
# Language: --lang, else QS_INSTALL_LANG, else English (same rule as install.sh since 2.0.141: the server locale does not select Turkish).
case "$LANG_ARG" in
  tr|en) UI_LANG="$LANG_ARG" ;;
  '') case "${QS_INSTALL_LANG:-en}" in tr) UI_LANG=tr ;; en|'') UI_LANG=en ;; *) printf '%s\n' "QS_INSTALL_LANG must be tr or en / QS_INSTALL_LANG tr ya da en olmalı" >&2; exit 2 ;; esac ;;
  *) printf '%s\n' "--lang tr ya da en olmalı / must be tr or en" >&2; exit 2 ;;
esac
t() { if [ "$UI_LANG" = tr ]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }   # t "Turkish" "English"

if [ "$HELP" = 1 ]; then
  if [ "$UI_LANG" = tr ]; then awk 'NR>1 && /^# Usage:/ {exit} NR>1 {sub(/^# ?/, ""); print}' "$0"
  else awk '/^# Usage:/ {p=1} p && /^set -uo/ {exit} p {sub(/^# ?/, ""); print}' "$0"; fi
  exit 0
fi

if [ -t 1 ]; then c_grn=$'\033[32m'; c_ylw=$'\033[33m'; c_red=$'\033[31m'; c_off=$'\033[0m'; else c_grn=; c_ylw=; c_red=; c_off=; fi
ok()   { printf '  %s✓%s %s\n' "$c_grn" "$c_off" "$*"; }
bad()  { printf '  %s✗%s %s\n' "$c_red" "$c_off" "$*"; }
note() { printf '%s[%s]%s %s\n' "$c_ylw" "$(t "ön koşul" "prerequisite")" "$c_off" "$*"; }
die()  { printf '%s[%s]%s %s\n' "$c_red" "$(t hata error)" "$c_off" "$*" >&2; exit 1; }

export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a
if [ "$(id -u)" = 0 ]; then SUDO=""; elif command -v sudo >/dev/null 2>&1; then SUDO="sudo"; else SUDO="__yok__"; fi
IS_APT=0; { [ -f /etc/debian_version ] && command -v apt-get >/dev/null 2>&1; } && IS_APT=1

# ask "question" -> 0 yes, 1 no. With --yes, yes; with no terminal, no (the commands are printed).
ask() {
  [ "$YES" = 1 ] && return 0
  [ -r /dev/tty ] || return 1
  local r; printf '%s %s ' "$1" "$(t "[E/h]" "[Y/n]")" > /dev/tty; read -r r < /dev/tty || return 1
  case "$r" in ""|e|E|evet|y|Y|yes) return 0 ;; *) return 1 ;; esac
}
can_fix() { [ "$IS_APT" = 1 ] && [ "$SUDO" != "__yok__" ] && [ "$CHECK_ONLY" = 0 ]; }
run() { echo "    \$ $*"; if [ -n "$SUDO" ]; then $SUDO "$@"; else "$@"; fi; }
pkg_installed() { dpkg-query -W -f='${Status}' "$1" 2>/dev/null | grep -q "install ok installed"; }

# ---------------------------------------------------------------- denetimler
node_major() { command -v node >/dev/null 2>&1 && node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0; }

check_node() {
  NODE_PROBLEM=""
  local m; m="$(node_major)"
  if [ "$m" = 0 ]; then NODE_PROBLEM="$(t "Node.js kurulu değil" "Node.js is not installed")"
  elif [ "$m" -lt "$MIN_NODE" ]; then NODE_PROBLEM="$(t "Node.js $(node -v) çok eski (en az $MIN_NODE)" "Node.js $(node -v) is too old (at least $MIN_NODE)")"
  elif ! command -v npm >/dev/null 2>&1; then NODE_PROBLEM="$(t "npm bulunamadı (Node.js kurulumu yarım kalmış olabilir)" "npm not found (the Node.js installation may be incomplete)")"
  fi
  if [ "$IS_APT" = 1 ]; then
    # An unfinished dpkg operation or Ubuntu's old Node packages (they clash with the files of the NodeSource package: libnode-dev, libnode72 ...)
    if [ -n "$(dpkg --audit 2>/dev/null)" ]; then NODE_PROBLEM="${NODE_PROBLEM:+$NODE_PROBLEM; }$(t "yarım kalmış paket kurulumu var (dpkg --audit)" "an unfinished package installation exists (dpkg --audit)")"; fi
    if { pkg_installed libnode-dev || pkg_installed libnode72; } && [ "$m" -lt "$MIN_NODE" ]; then
      NODE_PROBLEM="${NODE_PROBLEM:+$NODE_PROBLEM; }$(t "dağıtımın eski Node paketleri (libnode-dev/libnode72) yeni sürümle çakışıyor" "the distribution's old Node packages (libnode-dev/libnode72) conflict with the new version")"
    fi
  fi
  [ -z "$NODE_PROBLEM" ]
}

# Engine: Docker Engine or Podman. In Podman's docker compatibility layer there is no {{.ServerVersion}} (2.0.138 EC2 P6: a working Podman
# was reported as "Docker Engine is not running"); Podman is checked with 'podman info'. install.sh uses the 'docker' command (podman-docker).
ENGINE=""; ENGINE_VERSION=""
engine_is_podman() {
  docker --version 2>/dev/null | grep -qi podman && return 0
  ! command -v docker >/dev/null 2>&1 && command -v podman >/dev/null 2>&1
}
check_docker() {
  DOCKER_PROBLEM=""; DOCKER_KIND=""; ENGINE=""; ENGINE_VERSION=""
  if engine_is_podman; then
    ENGINE=podman
    local pout
    if ! pout="$(podman info --format '{{.Version.Version}}' 2>&1)"; then
      DOCKER_PROBLEM="$(t "Podman kurulu ama çalışmıyor ('podman info' hata verdi: $(printf '%s' "$pout" | head -n 1 | cut -c1-160))" "Podman is installed but does not work ('podman info' failed: $(printf '%s' "$pout" | head -n 1 | cut -c1-160))")"
      DOCKER_KIND=podman; return 1
    fi
    ENGINE_VERSION="$pout"
    if ! command -v docker >/dev/null 2>&1; then
      DOCKER_PROBLEM="$(t "Podman çalışıyor ama 'docker' komutu yok: podman-docker paketini kurun (dnf install podman-docker) ve podman.socket'i açın (systemctl enable --now podman.socket)" "Podman works but there is no 'docker' command: install the podman-docker package (dnf install podman-docker) and enable podman.socket (systemctl enable --now podman.socket)")"
      DOCKER_KIND=podman; return 1
    fi
  else
    if ! command -v docker >/dev/null 2>&1; then DOCKER_PROBLEM="$(t "Docker Engine kurulu değil" "Docker Engine is not installed")"; DOCKER_KIND=missing; return 1; fi
    ENGINE=docker
    local out
    if ! out="$(docker info --format '{{.ServerVersion}}' 2>&1)"; then
      if printf '%s' "$out" | grep -qi "permission denied"; then DOCKER_PROBLEM="$(t "bu kullanıcının ($(id -un)) Docker'a erişim yetkisi yok" "this user ($(id -un)) has no access to Docker")"; DOCKER_KIND=permission
      else DOCKER_PROBLEM="$(t "Docker Engine çalışmıyor" "Docker Engine is not running")"; DOCKER_KIND=stopped; fi
      return 1
    fi
    ENGINE_VERSION="$out"
  fi
  if ! docker compose version --short 2>/dev/null | grep -Eq '^v?[2-9]\.'; then
    DOCKER_PROBLEM="$(t "Docker Compose v2 eklentisi yok ('docker compose version' çalışmalı)" "the Docker Compose v2 plugin is missing ('docker compose version' must work)")"
    [ "$ENGINE" = podman ] && DOCKER_PROBLEM="$DOCKER_PROBLEM$(t ". RHEL/Rocky: Docker'ın RHEL deposundan docker-compose-plugin" ". RHEL/Rocky: docker-compose-plugin from Docker's RHEL repository")"
    DOCKER_KIND=compose; return 1
  fi
  return 0
}

# Start at boot on Podman (information, not a prerequisite): podman-restart.service alone does not start the product's unless-stopped containers, so install.sh (as root)
# writes its own unit qubesight-podman-start@<project>.service (2.0.141). Here only the state is written.
report_podman_boot() {
  [ "$ENGINE" = podman ] || return 0
  command -v systemctl >/dev/null 2>&1 || { note "$(t "Podman: systemd yok; sunucu yeniden başlayınca konteynerler kendiliğinden açılmaz." "Podman: no systemd; containers do not start by themselves after a reboot.")"; return 0; }
  if systemctl cat qubesight-podman-start@.service >/dev/null 2>&1; then
    ok "$(t "Podman açılış birimi (qubesight-podman-start@.service) kurulu: sunucu yeniden başlayınca QubeSight kendiliğinden açılır" "Podman boot unit (qubesight-podman-start@.service) is installed: QubeSight starts by itself after a reboot")"
  else
    note "$(t "Podman: kurulum (root) açılış birimini (qubesight-podman-start@<proje>.service) yazar; o olmadan sunucu yeniden başlayınca ürün konteynerleri kendiliğinden açılmaz." "Podman: the installation (as root) writes the boot unit (qubesight-podman-start@<project>.service); without it the product containers do not start by themselves after a reboot.")"
  fi
}

# ---------------------------------------------------------------- fixes (Ubuntu/Debian)
fix_node() {
  local old=()
  for p in libnode-dev libnode72 nodejs-doc npm; do pkg_installed "$p" && old+=("$p"); done
  if pkg_installed nodejs && [ "$(node_major)" -lt "$MIN_NODE" ]; then old+=(nodejs); fi
  run dpkg --configure -a || true
  [ ${#old[@]} -gt 0 ] && { run apt-get remove -y "${old[@]}" || return 1; }
  run apt-get -f install -y || return 1
  command -v curl >/dev/null 2>&1 || run apt-get install -y curl ca-certificates || return 1
  echo "    \$ curl -fsSL $NODE_SETUP_URL | ${SUDO:+$SUDO -E }bash -"
  curl -fsSL "$NODE_SETUP_URL" | ${SUDO:+$SUDO -E} bash - >/dev/null || return 1
  run apt-get install -y nodejs || return 1
  hash -r
}

fix_docker() {
  case "$DOCKER_KIND" in
    missing)
      command -v curl >/dev/null 2>&1 || run apt-get install -y curl ca-certificates || return 1
      echo "    \$ curl -fsSL https://get.docker.com | ${SUDO:+$SUDO }sh"
      curl -fsSL https://get.docker.com | ${SUDO:+$SUDO} sh >/dev/null || return 1
      run systemctl enable --now docker || return 1
      [ "$(id -u)" = 0 ] || run usermod -aG docker "$(id -un)" ;;
    stopped) run systemctl enable --now docker || return 1 ;;
    permission)
      run usermod -aG docker "$(id -un)" || return 1
      note "$(t "Grup üyeliği yeni oturumda geçerli olur: oturumu kapatıp açın (ya da 'newgrp docker') ve ./setup.sh'ı yeniden çalıştırın." "Group membership takes effect in a new session: log out and in again (or 'newgrp docker') and run ./setup.sh again.")"
      exit 0 ;;
    compose) run apt-get install -y docker-compose-plugin || return 1 ;;
    *) return 1 ;;   # podman: by hand with the distribution's package manager (see its message)
  esac
}

# ---------------------------------------------------------------- flow
t "QubeSight kurulum ön koşulları denetleniyor..." "Checking the QubeSight installation prerequisites..."; echo
FAILED=0
for step in node docker; do
  if "check_$step"; then
    if [ "$step" = node ]; then ok "Node.js $(node -v), npm $(npm -v 2>/dev/null)"
    elif [ "$ENGINE" = podman ]; then ok "Podman $ENGINE_VERSION, Compose $(docker compose version --short 2>/dev/null)"
    else ok "Docker $ENGINE_VERSION, Compose $(docker compose version --short 2>/dev/null)"; fi
    continue
  fi
  problem="NODE_PROBLEM"; [ "$step" = docker ] && problem="DOCKER_PROBLEM"
  bad "${!problem}"
  if can_fix && [ "$DOCKER_KIND" != podman ] && ask "  $(t "Otomatik düzeltilsin mi?" "Fix it automatically?")"; then
    if "fix_$step" && "check_$step"; then ok "$(t düzeltildi fixed)"; continue; fi
    bad "$(t "otomatik düzeltme başarısız oldu" "the automatic fix failed"): ${!problem}"
  elif [ "$CHECK_ONLY" = 0 ] && ! can_fix; then
    [ "$IS_APT" = 1 ] || note "$(t "Otomatik düzeltme yalnızca Ubuntu/Debian'da yapılır; elle kurun (bkz. README → Gereksinimler)." "Automatic fixes are done on Ubuntu/Debian only; install manually (see README → Requirements).")"
    [ "$SUDO" = "__yok__" ] && note "$(t "Düzeltmek için root ya da sudo gerekir." "Fixing needs root or sudo.")"
  fi
  FAILED=1
done
report_podman_boot

if [ "$FAILED" = 1 ]; then
  echo
  die "$(t "Ön koşullar eksik. Elle kurulum: README → Gereksinimler (Docker: https://docs.docker.com/engine/install/ · Node.js: $NODE_SETUP_URL). Sihirbazsız kurulum: ./install.sh" "Prerequisites are missing. Manual installation: README → Requirements (Docker: https://docs.docker.com/engine/install/ · Node.js: $NODE_SETUP_URL). Without the wizard: ./install.sh")"
fi
[ "$CHECK_ONLY" = 1 ] && { t "Tüm ön koşullar tamam." "All prerequisites are met."; echo; exit 0; }
echo
# setup.sh's language (--lang, QS_INSTALL_LANG or English) is passed to the wizard so that both outputs are in the same language.
[ -n "$LANG_ARG" ] || ARGS+=(--lang "$UI_LANG")
exec node scripts/installer/setup.cjs ${ARGS[@]+"${ARGS[@]}"}
