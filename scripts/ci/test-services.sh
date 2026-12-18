#!/usr/bin/env bash
# Starts temporary PostgreSQL + ClickHouse for Go integration tests (CI and local use the same path).
#   scripts/ci/test-services.sh up     -> starts the containers, waits until ready, prints the test environment variables
#   scripts/ci/test-services.sh down   -> removes the containers
# Load the printed variables with `set -a; . FILE; set +a` (or `>> "$GITHUB_ENV"`): a loader that matches the names with a regex like [A-Z_]+= silently drops the names that
# contain a digit (QUBESIGHT_TEST_WORM2_S3_*) and the Enterprise archive tests then fail for no product reason.
# Four disposable containers: PostgreSQL 16, ClickHouse, and TWO MinIO servers with Object Lock (immutable archive/WORM tests; docs/testing/2.0.138/cold-tier-ci.md).
# The second MinIO (QUBESIGHT_TEST_WORM2_S3_*) is the target of the archive move tests (TestArchiveMove*): without it they fail (QUBESIGHT_REQUIRE_WORM_TESTS=1).
# Also (turned off with QS_CI_EXTRA=0): a second ClickHouse whose time zone is not UTC (TZ=Europe/Istanbul) and a pair of two-replica ClickHouse with embedded Keeper. The cold tier tests (month partition boundary, replica check)
# CANNOT BE SKIPPED without these and fail; so a CI or contributor that runs only with the services this script starts also sees `go test ./...` green.
# Prefix and ports can be changed: QS_CI_PREFIX (qs-ci), QS_CI_PG_PORT (55433), QS_CI_CH_PORT (19001), QS_CI_CH_HTTP_PORT (19002), QS_CI_MINIO_PORT (19900), QS_CI_MINIO2_PORT (19901).
# MinIO: QS_CI_MINIO_IMAGE (default: the product's own image, built from deploy/minio/Containerfile; the official minio/minio images were removed),
# QS_CI_HOST_ADDR (the address by which both the host and the ClickHouse container reach MinIO; if empty, the host's primary address).
# The restore tests that let ClickHouse read a log copy from the control plane's temporary endpoint (url() with ranges) need that endpoint to be reachable from
# the container: it listens on every interface (QUBESIGHT_TEST_CH_FETCH_LISTEN) and ClickHouse is told the host address (QUBESIGHT_TEST_CH_FETCH_HOST, the same address as MinIO).
# The main ClickHouse also gets a local backup disk "backups" (the BACKUP/RESTORE live tests).
# The password belongs only to these disposable test servers; it has nothing to do with real installations. The WORM tests CANNOT BE SKIPPED: QUBESIGHT_REQUIRE_WORM_TESTS=1 is printed.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
PREFIX=${QS_CI_PREFIX:-qs-ci}
PG_PORT=${QS_CI_PG_PORT:-55433}
CH_PORT=${QS_CI_CH_PORT:-19001}
CH_HTTP_PORT=${QS_CI_CH_HTTP_PORT:-19002}
MINIO_PORT=${QS_CI_MINIO_PORT:-19900}
MINIO2_PORT=${QS_CI_MINIO2_PORT:-19901}
MINIO_IMAGE=${QS_CI_MINIO_IMAGE:-qubesight/minio:ci}
PW=${QS_CI_PASSWORD:-qubesight-ci}
S3_AK=${QS_CI_S3_ACCESS_KEY:-qsciminio}
S3_SK=${QS_CI_S3_SECRET_KEY:-qubesight-ci-minio}
CH_DIR="$ROOT/pipeline/clickhouse"
EXTRA=${QS_CI_EXTRA:-1}
CHTZ_PORT=${QS_CI_CHTZ_PORT:-19003}
REPL1_PORT=${QS_CI_REPL1_PORT:-19031}
REPL2_PORT=${QS_CI_REPL2_PORT:-19032}

down() {
	docker rm -f -v "$PREFIX-pg" "$PREFIX-ch" "$PREFIX-minio" "$PREFIX-minio2" "$PREFIX-chtz" "$PREFIX-repl-1" "$PREFIX-repl-2" >/dev/null 2>&1 || true
	docker network rm "$PREFIX-net" >/dev/null 2>&1 || true
}

# ch_args: common docker arguments that bind the product's ClickHouse settings.
ch_args() {
	echo -v "$CH_DIR/memory.xml:/etc/clickhouse-server/config.d/memory.xml:ro" \
		-v "$CH_DIR/system-logs.xml:/etc/clickhouse-server/config.d/system-logs.xml:ro" \
		-v "$CH_DIR/storage.local.xml:/etc/clickhouse-server/config.d/storage.local.xml:ro" \
		-v "$CH_DIR/users.xml:/etc/clickhouse-server/users.d/tuning.xml:ro" \
		-v "$CH_DIR/init.sql:/docker-entrypoint-initdb.d/init.sql:ro"
}

# extra_up: non-UTC ClickHouse + a two-replica pair (Keeper embedded in the first node).
extra_up() {
	docker run -d --name "$PREFIX-chtz" -p "127.0.0.1:$CHTZ_PORT:9000" \
		-e TZ=Europe/Istanbul -e CLICKHOUSE_USER=default -e CLICKHOUSE_PASSWORD="$PW" -e CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 \
		$(ch_args) clickhouse/clickhouse-server:26.8.65.19 >/dev/null
	local cfg
	cfg=$(mktemp -d)
	chmod 755 "$cfg"
	cat >"$cfg/zk.xml" <<XML
<clickhouse><zookeeper><node><host>$PREFIX-repl-1</host><port>9181</port></node></zookeeper><interserver_http_port>9009</interserver_http_port></clickhouse>
XML
	cat >"$cfg/keeper.xml" <<XML
<clickhouse><keeper_server><tcp_port>9181</tcp_port><server_id>1</server_id>
<log_storage_path>/var/lib/clickhouse/coordination/log</log_storage_path><snapshot_storage_path>/var/lib/clickhouse/coordination/snapshots</snapshot_storage_path>
<coordination_settings><operation_timeout_ms>10000</operation_timeout_ms><session_timeout_ms>30000</session_timeout_ms></coordination_settings>
<raft_configuration><server><id>1</id><hostname>$PREFIX-repl-1</hostname><port>9234</port></server></raft_configuration></keeper_server></clickhouse>
XML
	local n extra
	for n in 1 2; do
		echo "<clickhouse><macros><shard>01</shard><replica>r$n</replica></macros><interserver_http_host>$PREFIX-repl-$n</interserver_http_host></clickhouse>" >"$cfg/macros$n.xml"
	done
	docker network create "$PREFIX-net" >/dev/null
	for n in 1 2; do
		extra=()
		[ "$n" = 1 ] && extra=(-v "$cfg/keeper.xml:/etc/clickhouse-server/config.d/keeper.xml:ro")
		docker run -d --name "$PREFIX-repl-$n" --network "$PREFIX-net" -p "127.0.0.1:$((n == 1 ? REPL1_PORT : REPL2_PORT)):9000" \
			-e TZ=UTC -e CLICKHOUSE_USER=default -e CLICKHOUSE_PASSWORD="$PW" -e CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 \
			-v "$cfg/zk.xml:/etc/clickhouse-server/config.d/zk.xml:ro" -v "$cfg/macros$n.xml:/etc/clickhouse-server/config.d/macros.xml:ro" ${extra[@]+"${extra[@]}"} \
			-v "$CH_DIR/system-logs.xml:/etc/clickhouse-server/config.d/system-logs.xml:ro" clickhouse/clickhouse-server:26.8.65.19 >/dev/null
	done
	local i ok
	for _ in $(seq 1 90); do
		ok=1
		for n in "$PREFIX-chtz" "$PREFIX-repl-1" "$PREFIX-repl-2"; do
			docker exec "$n" clickhouse-client --password "$PW" -q "SELECT 1" >/dev/null 2>&1 || ok=0
		done
		[ "$ok" = 1 ] && break
		sleep 2
	done
	[ "$ok" = 1 ] || { echo "ek ClickHouse hizmetleri hazır olmadı" >&2; exit 1; }
	# The time zone server also needs the product's tables: init.sql runs in the entry point; wait for it to finish.
	for _ in $(seq 1 150); do
		i=$(docker exec "$PREFIX-chtz" clickhouse-client --password "$PW" -q \
			"SELECT count() FROM system.tables WHERE database='default' AND name IN ('global_db_activity_logs','unparsed_logs_queue')" 2>/dev/null || echo 0)
		[ "$i" = "2" ] && break
		sleep 2
	done
	sleep 5
}

# host_addr: the address by which both the host and the ClickHouse container reach MinIO.
host_addr() {
	if [ -n "${QS_CI_HOST_ADDR:-}" ]; then echo "$QS_CI_HOST_ADDR"; return; fi
	a=$(ip route get 1.1.1.1 2>/dev/null | awk '{for (i = 1; i <= NF; i++) if ($i == "src") { print $(i + 1); exit }}')
	[ -n "$a" ] || a=$(ipconfig getifaddr en0 2>/dev/null || ipconfig getifaddr en1 2>/dev/null || true)
	[ -n "$a" ] || a=$(hostname -I 2>/dev/null | awk '{print $1}')
	[ -n "$a" ] || { echo "ana makine adresi bulunamadı: QS_CI_HOST_ADDR verin" >&2; exit 1; }
	echo "$a"
}

# backups_conf: a local disk "backups" that BACKUP / RESTORE may use. The chbackup and recovery live tests write their backups to Disk('backups', ...);
# without it ClickHouse answers "The 'backups.allowed_disk' configuration parameter is not set" (Code 318).
backups_conf() {
	local d
	d=$(mktemp -d)
	chmod 755 "$d"
	cat >"$d/backups.xml" <<XML
<clickhouse><storage_configuration><disks><backups><type>local</type><path>/var/lib/clickhouse/qs_backups/</path></backups></disks></storage_configuration>
<backups><allowed_disk>backups</allowed_disk><allowed_path>/var/lib/clickhouse/qs_backups/</allowed_path></backups></clickhouse>
XML
	chmod 644 "$d/backups.xml"
	echo "$d/backups.xml"
}

up() {
	down
	local backups_xml
	backups_xml=$(backups_conf)
	docker run -d --name "$PREFIX-pg" -p "127.0.0.1:$PG_PORT:5432" \
		-e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=postgres postgres:16-alpine >/dev/null
	if ! docker image inspect "$MINIO_IMAGE" >/dev/null 2>&1; then
		docker build -q -t "$MINIO_IMAGE" -f "$ROOT/deploy/minio/Containerfile" "$ROOT/deploy/minio" >/dev/null
	fi
	docker run -d --name "$PREFIX-minio" -p "0.0.0.0:$MINIO_PORT:9000" \
		-e MINIO_ROOT_USER="$S3_AK" -e MINIO_ROOT_PASSWORD="$S3_SK" "$MINIO_IMAGE" server /data >/dev/null
	# Second server: the target of the archive move tests.
	docker run -d --name "$PREFIX-minio2" -p "0.0.0.0:$MINIO2_PORT:9000" \
		-e MINIO_ROOT_USER="$S3_AK" -e MINIO_ROOT_PASSWORD="$S3_SK" "$MINIO_IMAGE" server /data >/dev/null
	docker run -d --name "$PREFIX-ch" --add-host host.docker.internal:host-gateway -p "127.0.0.1:$CH_PORT:9000" -p "127.0.0.1:$CH_HTTP_PORT:8123" \
		-e TZ=UTC -e CLICKHOUSE_USER=default -e CLICKHOUSE_PASSWORD="$PW" -e CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 \
		-v "$CH_DIR/memory.xml:/etc/clickhouse-server/config.d/memory.xml:ro" \
		-v "$CH_DIR/system-logs.xml:/etc/clickhouse-server/config.d/system-logs.xml:ro" \
		-v "$CH_DIR/storage.local.xml:/etc/clickhouse-server/config.d/storage.local.xml:ro" \
		-v "$backups_xml:/etc/clickhouse-server/config.d/backups.xml:ro" \
		-v "$CH_DIR/users.xml:/etc/clickhouse-server/users.d/tuning.xml:ro" \
		-v "$CH_DIR/init.sql:/docker-entrypoint-initdb.d/init.sql:ro" \
		clickhouse/clickhouse-server:26.8.65.19 >/dev/null

	for _ in $(seq 1 90); do
		docker exec "$PREFIX-pg" pg_isready -U postgres >/dev/null 2>&1 && break
		sleep 2
	done
	docker exec "$PREFIX-pg" pg_isready -U postgres >/dev/null
	# Until init.sql finishes the table count is misleading: if two of the last tables have been created it counts as ready.
	for _ in $(seq 1 150); do
		n=$(docker exec "$PREFIX-ch" clickhouse-client --password "$PW" -q \
			"SELECT count() FROM system.tables WHERE database='default' AND name IN ('global_db_activity_logs','unparsed_logs_queue')" 2>/dev/null || echo 0)
		[ "$n" = "2" ] && break
		sleep 2
	done
	[ "$n" = "2" ] || { docker logs "$PREFIX-ch" 2>&1 | tail -40 >&2; echo "ClickHouse hazır olmadı" >&2; exit 1; }
	sleep 5 # init.sql'in kalan ifadeleri
	for _ in $(seq 1 60); do
		curl -sf "http://127.0.0.1:$MINIO_PORT/minio/health/live" >/dev/null 2>&1 && break
		sleep 2
	done
	curl -sf "http://127.0.0.1:$MINIO_PORT/minio/health/live" >/dev/null || { docker logs "$PREFIX-minio" 2>&1 | tail -20 >&2; echo "MinIO hazır olmadı" >&2; exit 1; }
	for _ in $(seq 1 60); do
		curl -sf "http://127.0.0.1:$MINIO2_PORT/minio/health/live" >/dev/null 2>&1 && break
		sleep 2
	done
	curl -sf "http://127.0.0.1:$MINIO2_PORT/minio/health/live" >/dev/null || { docker logs "$PREFIX-minio2" 2>&1 | tail -20 >&2; echo "the second MinIO is not ready" >&2; exit 1; }
	addr=$(host_addr)
	[ "$EXTRA" = 0 ] || extra_up

	dsn="postgres://postgres:$PW@127.0.0.1:$PG_PORT/postgres?sslmode=disable"
	cat <<ENV
QUBESIGHT_TEST_POSTGRES_ADMIN_DSN=$dsn
POSTGRES_METADATA_DSN=$dsn
QUBESIGHT_TEST_CLICKHOUSE_ADDR=127.0.0.1:$CH_PORT
QUBESIGHT_TEST_CLICKHOUSE_PASSWORD=$PW
QUBESIGHT_TEST_CLICKHOUSE_HTTP_ADDR=127.0.0.1:$CH_HTTP_PORT
QUBESIGHT_TEST_CLICKHOUSE_USER=default
QUBESIGHT_TEST_WORM_S3_ENDPOINT=$addr:$MINIO_PORT
QUBESIGHT_TEST_WORM_S3_ACCESS_KEY=$S3_AK
QUBESIGHT_TEST_WORM_S3_SECRET_KEY=$S3_SK
QUBESIGHT_TEST_WORM2_S3_ENDPOINT=$addr:$MINIO2_PORT
QUBESIGHT_TEST_WORM2_S3_ACCESS_KEY=$S3_AK
QUBESIGHT_TEST_WORM2_S3_SECRET_KEY=$S3_SK
QUBESIGHT_REQUIRE_WORM_TESTS=1
QUBESIGHT_TEST_CH_FETCH_LISTEN=0.0.0.0
QUBESIGHT_TEST_CH_FETCH_HOST=$addr
ENV
	if [ "$EXTRA" != 0 ]; then
		cat <<ENV
QUBESIGHT_TEST_CLICKHOUSE_ADDR_TZ=127.0.0.1:$CHTZ_PORT
QUBESIGHT_TEST_CH_REPL_A=127.0.0.1:$REPL1_PORT
QUBESIGHT_TEST_CH_REPL_B=127.0.0.1:$REPL2_PORT
QUBESIGHT_TEST_CH_REPL_USER=default
QUBESIGHT_TEST_CH_REPL_PASSWORD=$PW
ENV
	fi
}

case "${1:-}" in
up) up ;;
down) down ;;
*) echo "kullanım: $0 up|down" >&2; exit 2 ;;
esac
