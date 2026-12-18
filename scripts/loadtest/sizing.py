#!/usr/bin/env python3
"""QubeSight ingest pipeline sizing calculator.

For a given sustained event rate (events/s) it calculates the CPU / RAM / disk requirement of Vector, Redpanda (Kafka), the worker and ClickHouse, and what happens if
the rate exceeds capacity (backlog, lag, drain time). The coefficients come from the measurements in the "Measurements (real server)" section of docs/PERFORMANCE.md; the
status of each coefficient is stated: measured | extrapolated (linear extrapolation beyond the measured range) | assumed (could not be measured). In the JSON output the
status values keep their original (Turkish) identifiers ("ölçüldü", "uzatma", "varsayım"), which are shared with the Go model; the text and Markdown output show them in English.

  python3 scripts/loadtest/sizing.py --eps 10000                       # Guardium/syslog path (Vector parses)
  python3 scripts/loadtest/sizing.py --eps 10000 --path kafka          # Filebeat / Event Hub / Kinesis / direct Kafka (no Vector)
  python3 scripts/loadtest/sizing.py --eps 10000 --retention-days 180 --buffer-hours 24 --compression lz4
  python3 scripts/loadtest/sizing.py --table                           # 1k ... 50k events/s
  python3 scripts/loadtest/sizing.py --eps 10000 --spike-eps 30000 --spike-minutes 15
  python3 scripts/loadtest/sizing.py --eps 10000 --json

The result is a STARTING point. The measurements were synthetic (≈ 1.9 KB events, a narrow set of SQL); enter your own event size (--event-bytes), the bytes per event in
ClickHouse (--ch-bytes-per-event) and your SQL mix (--sql-mix heavy), and verify the size you choose on your own server with `ingest_load.py`. Python 3.6+ is enough.
"""
import argparse
import collections
import json
import math
import os
import sys

Const = collections.namedtuple("Const", "value status note")

# The coefficients are in a single file (shared with cmd/control-plane/internal/capacity in Go): the measurement source and status are written next to each coefficient.
MODEL_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "cmd", "control-plane", "internal", "capacity", "model.json")


def load_model(path=MODEL_PATH):
    with open(path, encoding="utf-8") as f:
        raw = json.load(f)
    consts = {k: Const(v["value"], v["status"], v["note"]) for k, v in raw["constants"].items()}
    return consts, raw["headroom"], raw["syslog_vector_cpu_limit"]


K, HEADROOM, SYSLOG_VECTOR_CPU_LIMIT = load_model()  # HEADROOM: plan to run at 70% of capacity; SYSLOG_VECTOR_CPU_LIMIT: CPU limit per Vector instance (>= 1.5 needed; more gains nothing)


def c(name):
    return K[name].value


def ceil_to(x, step=1.0):
    return math.ceil(x / step - 1e-9) * step


def fmt_bytes(n):
    for unit, size in (("TiB", 1 << 40), ("GiB", 1 << 30), ("MiB", 1 << 20)):
        if n >= size:
            return "%.1f %s" % (n / size, unit)
    return "%.0f KiB" % (n / 1024.0)


def worker_plan(eps, headroom, sql_mix, per_worker=None):
    """Required worker replica count, partition count, planned capacity and the per-worker ceiling (the measured value if per_worker is given)."""
    if not per_worker or per_worker <= 0:
        per_worker = c("worker_eps_heavy") if sql_mix == "heavy" else c("worker_eps")
    required = eps / (1.0 - headroom)
    if required <= per_worker:
        return 1, 1, per_worker, per_worker
    n = int(math.ceil(required / (per_worker * c("worker_scale_eff"))))
    return n, max(4, int(ceil_to(2 * n, 2))), n * per_worker * c("worker_scale_eff"), per_worker


def plan(eps, path="syslog", event_bytes=None, retention_days=30, buffer_hours=24, compression=None, ch_bytes=None, headroom=HEADROOM, sql_mix="simple",
         query_cores=None, query_ram=None, compress_ratio=None, measured_worker_eps=None, cold_years=5):
    """Resources, disk and confidence flags for a rate (a dict)."""
    heavy = sql_mix == "heavy"
    keps = eps / 1000.0
    if compression is None:  # Vector now compresses its Kafka output with lz4 (default); senders on the Kafka path use their own setting
        compression = "lz4" if path == "syslog" else "none"
    if event_bytes is None:
        event_bytes = c("event_bytes_heavy") if heavy else (c("event_bytes_syslog") if path == "syslog" else c("event_bytes"))
    query_cores = c("query_cores") if query_cores is None else query_cores
    query_ram = c("query_ram_gib") if query_ram is None else query_ram
    ch_bytes = (c("ch_bytes_per_event_heavy") if heavy else c("ch_bytes_per_event")) if ch_bytes is None else ch_bytes
    ratio = c("compress_ratio") if compress_ratio is None else compress_ratio

    workers, partitions, worker_capacity, per_worker = worker_plan(eps, headroom, sql_mix, measured_worker_eps)
    worker_ram = c("worker_ram_gib_heavy") if heavy else c("worker_ram_gib")

    vec = None
    vector_capacity = None
    if path == "syslog":
        n_vec = max(1, int(math.ceil(eps / (c("vector_parse_eps") * (1.0 - headroom)))))
        vec = {"instances": n_vec, "cpu_limit_each": SYSLOG_VECTOR_CPU_LIMIT, "cpu_usage": round(c("vector_parse_cpu_per_keps") * keps, 2),
               "cpu_reserve": ceil_to(c("vector_parse_cpu_per_keps") * keps / (1.0 - headroom), 0.5), "ram_gib_each": 0.25,
               "raw_intake_cpu": round(eps / c("vector_raw_eps_per_cpu"), 2)}
        vector_capacity = n_vec * c("vector_parse_eps")

    ch_avg = c("ch_cpu_base") + (c("ch_cpu_per_keps_heavy") if heavy else c("ch_cpu_per_keps")) * keps
    ch_peak = max(1.0, ch_avg * c("ch_peak_factor"))
    ch_ram_ingest = c("ch_ram_base_gib") + c("ch_ram_per_keps") * keps

    rp_event = event_bytes * c("rp_overhead")
    if compression != "none":
        rp_event = rp_event / ratio
    rp_avg = c("rp_cpu_base") + c("rp_cpu_per_keps") * keps
    rp_cpu = max(1.0, ceil_to(rp_avg))
    rp_smp = 1 if keps <= 40 else int(ceil_to(rp_avg / 0.6))

    ch_day = eps * 86400.0 * ch_bytes
    ch = {"cpu_ingest_avg": round(ch_avg, 2), "cpu_ingest_peak": round(ch_peak, 2), "cpu_min": ceil_to(max(2.0, ch_peak)),
          "cpu_recommended": ceil_to(max(2.0, ch_peak) + query_cores), "ram_ingest_gib": round(ch_ram_ingest, 1),
          "ram_recommended_gib": ceil_to(ch_ram_ingest + query_ram, 4), "disk_per_day_bytes": ch_day, "disk_total_bytes": ch_day * retention_days * 1.25,
          "bytes_per_event": ch_bytes, "retention_days": retention_days}
    rp = {"cpu": rp_cpu, "cpu_avg": round(rp_avg, 2), "smp": rp_smp, "ram_gib": 2.0, "bytes_per_event": rp_event, "buffer_hours": buffer_hours,
          "buffer_bytes": eps * rp_event * buffer_hours * 3600.0, "per_day_bytes": eps * rp_event * 86400.0, "compression": compression, "event_bytes": event_bytes}

    capacity = min([x for x in (worker_capacity, vector_capacity) if x])
    vec_cpu = vec["cpu_reserve"] if vec else 0
    vec_ram = vec["instances"] * vec["ram_gib_each"] if vec else 0
    cpu_total = workers * c("worker_cpu") + ch["cpu_recommended"] + rp_cpu + vec_cpu + c("other_cpu")
    ram_total = workers * worker_ram + ch["ram_recommended_gib"] + rp["ram_gib"] + vec_ram + c("other_ram_gib")
    # Minimum: ingest only (no dashboard/report queries); ClickHouse sized to the peak, Redpanda --memory 1G.
    ch["ram_min_gib"] = ceil_to(ch_ram_ingest, 2)
    cpu_min = workers * c("worker_cpu") + ch["cpu_min"] + rp_cpu + vec_cpu + c("other_cpu_min")
    ram_min = workers * worker_ram + ch["ram_min_gib"] + 1.0 + vec_ram + c("other_ram_gib_min")

    # Confidence: if the rate is within the range a measured configuration sustained it is "measured"; beyond it is linear extrapolation. Highest sustained rates measured:
    # Kafka path short SQL 13.5k (2 partitions + 2 workers), heavy SQL 2.8k (single worker); on the syslog path a single Vector instance 3.5k.
    measured_max = c("measured_max_eps_heavy") if heavy else c("measured_max_eps")
    if path == "syslog":
        measured_max = min(measured_max, c("vector_parse_eps"))
    confidence = "ölçüldü" if eps <= measured_max else "uzatma"
    if measured_worker_eps and measured_worker_eps > 0 and path == "kafka":
        confidence = "ölçüldü (bu ortam)"  # the worker ceiling was measured in this environment (Settings -> Benchmark or ingest_load.py)

    # Archive (locked MinIO; on the witness node or on a single server) disk plan: the same formula as clusternode.EstimateArchive (2.0.140).
    gib = float(1 << 30)
    arch_row = c("arch_ratio") * ch_bytes
    arch_day = eps * 86400.0 * arch_row
    arch_total = (arch_day * 365 * cold_years + arch_day * c("arch_block_factor") * c("arch_block_days") + c("arch_manifest_gib_year") * gib * cold_years) * c("arch_headroom") + c("arch_base_gib") * gib
    archive = {"cold_years": cold_years, "bytes_per_row": round(arch_row, 2), "per_day_bytes": float(math.floor(arch_day + 0.5)),
               "year_bytes": float(math.floor((arch_day * 365 + c("arch_manifest_gib_year") * gib) * c("arch_headroom") + 0.5)), "total_bytes": float(math.floor(arch_total + 0.5)),
               "witness_vs_node_factor": round(arch_total / ch["disk_total_bytes"], 2) if ch["disk_total_bytes"] > 0 else 0.0}
    result = {"eps": eps, "path": path, "headroom": headroom, "sql_mix": sql_mix, "capacity_eps": capacity, "confidence": confidence,
            "worker": {"replicas": workers, "cpu_each": c("worker_cpu"), "ram_gib_each": worker_ram, "partitions": partitions, "capacity_eps": worker_capacity, "per_worker_eps": per_worker},
            "vector": vec, "clickhouse": ch, "redpanda": rp, "archive": archive, "host_total": {"cpu": cpu_total, "ram_gib": ram_total}, "host_min": {"cpu": cpu_min, "ram_gib": ram_min}}
    result["env"] = env_recommendation(result)
    return result


VECTOR_CPU_CHOICES = (0.5, 1.0, 1.5, 2.0)


def env_recommendation(p):
    """The compose .env equivalent of the plan (only the keys compose reads); the same as capacity.envRecommendation in Go."""
    env = {
        "WORKER_CPUS": "%.1f" % p["worker"]["cpu_each"],
        "WORKER_MEMORY": "%dG" % int(math.ceil(p["worker"]["ram_gib_each"])),
        "CLICKHOUSE_CPUS": "%.1f" % p["clickhouse"]["cpu_recommended"],
        "CLICKHOUSE_MEMORY": "%dG" % int(p["clickhouse"]["ram_recommended_gib"]),
    }
    vec = p["vector"]
    if vec:
        usage = vec["cpu_usage"] / vec["instances"] / (1.0 - p["headroom"])
        pick = VECTOR_CPU_CHOICES[-1]
        for v in VECTOR_CPU_CHOICES:
            if v >= usage - 1e-9:
                pick = v
                break
        env["VECTOR_CPUS"] = "%.1f" % pick
        env["VECTOR_MEMORY"] = "512M"
    return env


def overload(capacity_eps, base_eps, spike_eps, spike_minutes, rp_bytes_per_event, retention_days):
    """When the rate exceeds capacity: backlog, lag and drain time."""
    growth = max(0.0, spike_eps - capacity_eps)
    backlog = growth * spike_minutes * 60.0
    out = {"capacity_eps": capacity_eps, "spike_eps": spike_eps, "spike_minutes": spike_minutes, "backlog_events": backlog, "backlog_bytes": backlog * rp_bytes_per_event,
           "lag_seconds_at_end": backlog / capacity_eps if capacity_eps else float("inf")}
    free = capacity_eps - base_eps
    out["drain_seconds"] = (backlog / free) if free > 0 else float("inf")
    # If the oldest unprocessed event exceeds the retention period during a sustained overrun Redpanda deletes it: loss starts at this point.
    out["sustained_expiry_days"] = (retention_days * capacity_eps / (spike_eps - capacity_eps)) if spike_eps > capacity_eps else None
    return out


def human_secs(s):
    if s == float("inf"):
        return "never (the base rate is equal to or above capacity)"
    if s < 90:
        return "%.0f s" % s
    if s < 5400:
        return "%.0f min" % (s / 60.0)
    if s < 172800:
        return "%.1f hours" % (s / 3600.0)
    return "%.1f days" % (s / 86400.0)


def thousands(n):
    return format(int(round(n)), ",")


# Display names of the coefficient/confidence status identifiers (the identifiers themselves are shared with the Go model and stay as they are in JSON).
STATUS_EN = {"ölçüldü": "measured", "uzatma": "extrapolated", "varsayım": "assumed", "gözlem": "observed", "ölçüldü (bu ortam)": "measured (this environment)"}


def st(x):
    return STATUS_EN.get(x, x)


def render(p, spike=None):
    w, ch, rp, vec, tot = p["worker"], p["clickhouse"], p["redpanda"], p["vector"], p["host_total"]
    lines = ["Target: %s events/s sustained (%s path, %s SQL), headroom %d%%  →  planned capacity ≈ %s events/s   [%s]" % (
        thousands(p["eps"]), "syslog (parsed by Vector)" if p["path"] == "syslog" else "Kafka (no Vector)", "heavy" if p["sql_mix"] == "heavy" else "short", int(p["headroom"] * 100),
        thousands(p["capacity_eps"]), st(p["confidence"])), ""]
    rows = []
    if vec:
        rows.append(("Vector", "%d instance(s) × %.0f CPU limit (usage ≈ %.1f cores) / %.2f GiB" % (vec["instances"], vec["cpu_limit_each"], vec["cpu_usage"], vec["ram_gib_each"]),
                     "ceiling per instance ≈ %s lines/s; more than one instance needs a TCP load balancer in front" % thousands(c("vector_parse_eps"))))
    rows.append(("worker", "%d replica(s) × %.0f CPU / %.0f GiB" % (w["replicas"], w["cpu_each"], w["ram_gib_each"]),
                 "topic needs at least %d partition(s); ceiling per replica ≈ %s events/s" % (w["partitions"], thousands(c("worker_eps_heavy") if p["sql_mix"] == "heavy" else c("worker_eps")))))
    rows.append(("Redpanda", "%.0f CPU (--smp %d) / %.0f GiB RAM" % (rp["cpu"], rp["smp"], rp["ram_gib"]),
                 "message ≈ %.0f B (%s); %s-hour buffer = %s" % (rp["bytes_per_event"], "uncompressed" if rp["compression"] == "none" else rp["compression"] + ", ratio assumed",
                                                                 thousands(rp["buffer_hours"]), fmt_bytes(rp["buffer_bytes"]))))
    rows.append(("ClickHouse", "minimum %.0f vCPU / %.0f GiB; recommended %.0f vCPU / %.0f GiB" % (ch["cpu_min"], ch["ram_min_gib"], ch["cpu_recommended"], ch["ram_recommended_gib"]),
                 "ingest: %.1f cores avg, %.1f peak, %.1f GiB; recommended = + dashboard/report query share" % (ch["cpu_ingest_avg"], ch["cpu_ingest_peak"], ch["ram_ingest_gib"])))
    rows.append(("Other", "minimum %.0f vCPU / %.0f GiB; recommended %.0f vCPU / %.0f GiB" % (c("other_cpu_min"), c("other_ram_gib_min"), c("other_cpu"), c("other_ram_gib")), "control-plane + PostgreSQL + UI [assumed]"))
    mn = p["host_min"]
    rows.append(("TOTAL host", "minimum ≈ %.0f vCPU / %.0f GiB; recommended ≈ %.0f vCPU / %.0f GiB" % (mn["cpu"], mn["ram_gib"], tot["cpu"], tot["ram_gib"]), ""))
    lines.append("%-12s %-62s %s" % ("Component", "Resources", "Note"))
    for r in rows:
        lines.append("%-12s %-62s %s" % r)
    lines += ["", "Disk: ClickHouse %s/day (%d B/event) → %d days retention = %s (including +25%% merge headroom)." % (
        fmt_bytes(ch["disk_per_day_bytes"]), ch["bytes_per_event"], ch["retention_days"], fmt_bytes(ch["disk_total_bytes"])),
        "      Redpanda writes %s/day: the default retention (7 days, no size limit) takes ≈ %s at this rate; for a %s-hour buffer set retention.bytes ≈ %s (+ headroom) so that the disk does not fill up." % (
            fmt_bytes(rp["per_day_bytes"]), fmt_bytes(rp["per_day_bytes"] * 7), thousands(rp["buffer_hours"]), fmt_bytes(rp["buffer_bytes"]))]
    ar = p["archive"]
    lines += ["      Archive (product-managed locked MinIO; on the witness node in a cluster): ≈ %s over %d years of retention (yearly growth ≈ %s, ≈ %.1f B/row, +20%% headroom + 10 GiB base); the witness disk should be ≈ %.1f times the activity disk of a data node." % (
        fmt_bytes(ar["total_bytes"]), ar["cold_years"], fmt_bytes(ar["year_bytes"]), ar["bytes_per_row"], ar["witness_vs_node_factor"])]
    if spike:
        lines += ["", "Above capacity (%s events/s, %d min; base %s events/s):" % (thousands(spike["spike_eps"]), spike["spike_minutes"], thousands(p["eps"]))]
        if spike["backlog_events"] <= 0:
            lines.append("  Capacity is not exceeded: no backlog builds up.")
        else:
            lines.append("  Backlog: %s events (≈ %s of Redpanda disk); the newest visible event is %s behind (dashboards and DB_ALERT are that late too)." % (
                thousands(spike["backlog_events"]), fmt_bytes(spike["backlog_bytes"]), human_secs(spike["lag_seconds_at_end"])))
            lines.append("  When the load returns to the base rate the backlog drains in %s. No events are lost (unless the Redpanda retention expires)." % human_secs(spike["drain_seconds"]))
            if spike["sustained_expiry_days"]:
                lines.append("  If the overrun is SUSTAINED: the oldest unprocessed event exceeds the retention period after ≈ %.1f days and is deleted (loss begins)." % spike["sustained_expiry_days"])
            if p["path"] == "syslog":
                lines.append("  Note: if Vector's parsing capacity is exceeded the backlog builds up on the sender side, not in Redpanda (TCP back-pressure); the sender slows down or queues.")
    lines += ["", "Coefficient statuses: " + "; ".join("%s=%s [%s]" % (k, v.value, st(v.status)) for k, v in sorted(K.items())
                                                    if k in ("worker_eps", "worker_eps_heavy", "vector_parse_eps", "ch_cpu_per_keps", "ch_bytes_per_event", "compress_ratio", "query_cores", "other_cpu"))]
    return "\n".join(lines)


TIERS = (1000, 2000, 5000, 10000, 20000, 50000)


def render_table(args):
    out = []
    md = getattr(args, "markdown", False)
    for path in ("syslog", "kafka") if args.path == "both" else (args.path,):
        title = "Syslog path (Guardium → Vector → Kafka → worker → ClickHouse)" if path == "syslog" else "Kafka path (Filebeat / Event Hub / Kinesis / direct Kafka → worker → ClickHouse)"
        note = "%s SQL, ClickHouse retention %d days, Redpanda buffer %d hours, message compression: %s" % (
            "heavy" if args.sql_mix == "heavy" else "short", args.retention_days, args.buffer_hours, args.compression or ("lz4 (Vector)" if path == "syslog" else "none"))
        out.append(("**%s** — %s" if md else "%s — %s") % (title, note))
        if md:
            out.append("")
        cols = ["events/s", "Vector", "worker (partitions)", "Redpanda", "ClickHouse minimum → recommended", "TOTAL host minimum → recommended", "ClickHouse disk/day", "Redpanda disk/day", "confidence"]
        rows = []
        for eps in TIERS:
            p = plan(eps, path, args.event_bytes, args.retention_days, args.buffer_hours, args.compression, args.ch_bytes_per_event, args.headroom, args.sql_mix)
            w, ch, rp, vec, tot, mn = p["worker"], p["clickhouse"], p["redpanda"], p["vector"], p["host_total"], p["host_min"]
            rows.append([thousands(eps), ("%d × 2 CPU (≈ %.1f cores)" % (vec["instances"], vec["cpu_usage"])) if vec else "-",
                         "%d × 1 CPU/%.0f GiB (%d partition(s))" % (w["replicas"], w["ram_gib_each"], w["partitions"]), "%.0f CPU / %.0f GiB" % (rp["cpu"], rp["ram_gib"]),
                         "%.0f vCPU/%.0f GiB → %.0f vCPU/%.0f GiB" % (ch["cpu_min"], ch["ram_min_gib"], ch["cpu_recommended"], ch["ram_recommended_gib"]),
                         "≈ %.0f vCPU/%.0f GiB → %.0f vCPU/%.0f GiB" % (mn["cpu"], mn["ram_gib"], tot["cpu"], tot["ram_gib"]),
                         fmt_bytes(ch["disk_per_day_bytes"]), fmt_bytes(rp["per_day_bytes"]), st(p["confidence"])])
        if md:
            out.append("| " + " | ".join(cols) + " |")
            out.append("|" + "|".join("---" for _ in cols) + "|")
            out += ["| " + " | ".join(r) + " |" for r in rows]
        else:
            widths = [max(len(cols[i]), max(len(r[i]) for r in rows)) for i in range(len(cols))]
            out.append(" | ".join(cols[i].ljust(widths[i]) for i in range(len(cols))))
            out.append("-+-".join("-" * w for w in widths))
            out += [" | ".join(r[i].ljust(widths[i]) for i in range(len(cols))) for r in rows]
        out.append("")
    return "\n".join(out).rstrip()


GOLDEN_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "cmd", "control-plane", "internal", "capacity", "testdata", "golden.json")


def golden_view(p):
    """The output subset compared with capacity.Recommend in Go (proves that the algorithm stays equal in both languages)."""
    vec = p["vector"]
    return {
        "capacity_eps": p["capacity_eps"], "confidence": p["confidence"],
        "worker": {k: p["worker"][k] for k in ("replicas", "partitions", "capacity_eps", "per_worker_eps", "ram_gib_each", "cpu_each")},
        "vector": None if not vec else {k: vec[k] for k in ("instances", "cpu_usage", "cpu_reserve", "cpu_limit_each", "raw_intake_cpu")},
        "clickhouse": {k: p["clickhouse"][k] for k in ("cpu_ingest_avg", "cpu_ingest_peak", "cpu_min", "cpu_recommended", "ram_ingest_gib", "ram_min_gib", "ram_recommended_gib",
                                                         "disk_per_day_bytes", "disk_total_bytes", "bytes_per_event")},
        "redpanda": {k: p["redpanda"][k] for k in ("cpu", "cpu_avg", "smp", "bytes_per_event", "buffer_bytes", "per_day_bytes", "compression", "event_bytes")},
        "archive": {k: p["archive"][k] for k in ("cold_years", "bytes_per_row", "per_day_bytes", "year_bytes", "total_bytes", "witness_vs_node_factor")},
        "host_min": p["host_min"], "host_total": p["host_total"], "env": p["env"],
    }


def golden_cases():
    inputs = []
    for path in ("syslog", "kafka"):
        for mix in ("simple", "heavy"):
            for eps in (500, 1000, 2000, 3500, 5000, 7000, 10000, 20000, 50000):
                inputs.append({"eps": eps, "path": path, "sql_mix": mix})
    inputs += [
        {"eps": 10000, "path": "syslog", "sql_mix": "simple", "retention_days": 90, "buffer_hours": 48},
        {"eps": 10000, "path": "kafka", "sql_mix": "simple", "compression": "zstd", "compress_ratio": 6.0},
        {"eps": 10000, "path": "kafka", "sql_mix": "simple", "measured_worker_eps": 5000},
        {"eps": 4000, "path": "syslog", "sql_mix": "heavy", "measured_worker_eps": 1800},
        {"eps": 12000, "path": "kafka", "sql_mix": "simple", "headroom": 0.2, "query_cores": 8, "query_ram_gib": 16},
        {"eps": 8000, "path": "syslog", "sql_mix": "simple", "event_bytes": 3000, "ch_bytes_per_event": 400},
    ]
    cases = []
    for inp in inputs:
        p = plan(inp["eps"], inp.get("path", "syslog"), inp.get("event_bytes"), inp.get("retention_days", 30), inp.get("buffer_hours", 24), inp.get("compression"),
                 inp.get("ch_bytes_per_event"), inp.get("headroom", HEADROOM), inp.get("sql_mix", "simple"), inp.get("query_cores"), inp.get("query_ram_gib"),
                 inp.get("compress_ratio"), inp.get("measured_worker_eps"))
        cases.append({"input": inp, "output": golden_view(p)})
    return cases


def golden_json():
    return json.dumps(golden_cases(), ensure_ascii=False, indent=1, sort_keys=True) + "\n"


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--eps", type=float, help="sustained event rate (events/s)")
    ap.add_argument("--table", action="store_true", help="table for the standard tiers (1k ... 50k events/s)")
    ap.add_argument("--path", choices=("syslog", "kafka", "both"), default=None, help="syslog: Guardium/syslog → Vector (default); kafka: Filebeat/Event Hub/Kinesis/direct Kafka")
    ap.add_argument("--sql-mix", choices=("simple", "heavy"), default="simple", help="heavy: long ORM queries, bulk INSERT, large IN lists, T-SQL (the worker ceiling drops)")
    ap.add_argument("--event-bytes", type=int, default=None, help="average message size in Redpanda (bytes); default: syslog path 2600, Kafka path 1900, heavy SQL 3800")
    ap.add_argument("--retention-days", type=int, default=30, help="days events are kept in ClickHouse")
    ap.add_argument("--buffer-hours", type=float, default=24, help="how long (hours) Redpanda should be able to buffer during a worker/ClickHouse outage")
    ap.add_argument("--compression", choices=("none", "lz4", "zstd", "snappy"), default=None, help="Kafka message compression (default: lz4 on the syslog path = Vector's current setting, none on the Kafka path)")
    ap.add_argument("--compress-ratio", type=float, default=None, help="compression ratio assumption (default 5; 19 was measured on the synthetic load)")
    ap.add_argument("--ch-bytes-per-event", type=float, default=None, help="disk bytes per event in ClickHouse (measure with your own data; docs/PERFORMANCE.md)")
    ap.add_argument("--headroom", type=float, default=HEADROOM, help="capacity headroom (0.3 = run at 70%% of capacity)")
    ap.add_argument("--query-cores", type=float, default=None, help="ClickHouse CPU share for dashboard/report queries")
    ap.add_argument("--spike-eps", type=float, help="overrun analysis: temporary rate (events/s)")
    ap.add_argument("--spike-minutes", type=float, default=15, help="duration of the overrun (minutes)")
    ap.add_argument("--json", action="store_true", help="machine-readable output")
    ap.add_argument("--markdown", action="store_true", help="write the --table output as a Markdown table (docs/PERFORMANCE.md)")
    ap.add_argument("--measured-worker-eps", type=float, default=None, help="the value you measured in this environment as the per-worker ceiling (Settings → Benchmark or ingest_load.py); default: the laboratory measurement")
    ap.add_argument("--env", action="store_true", help="write the recommended compose .env values as KEY=VALUE lines (install.sh reads this)")
    ap.add_argument("--write-golden", action="store_true", help="regenerate the golden file of the parity test with Go (internal/capacity/testdata/golden.json)")
    args = ap.parse_args(argv)

    if args.write_golden:
        with open(GOLDEN_PATH, "w", encoding="utf-8") as f:
            f.write(golden_json())
        print("written:", os.path.normpath(GOLDEN_PATH))
        return 0

    if args.table:
        args.path = args.path or "both"
        print(render_table(args))
        return 0
    if not args.eps or args.eps <= 0:
        ap.error("--eps (veya --table) gerekli")
    path = args.path or "syslog"
    if path == "both":
        ap.error("--path both can only be used with --table")
    p = plan(args.eps, path, args.event_bytes, args.retention_days, args.buffer_hours, args.compression, args.ch_bytes_per_event, args.headroom, args.sql_mix,
             args.query_cores, None, args.compress_ratio, args.measured_worker_eps)
    if args.env:
        for key in sorted(p["env"]):
            print("%s=%s" % (key, p["env"][key]))
        return 0
    spike = overload(p["capacity_eps"], args.eps, args.spike_eps, args.spike_minutes, p["redpanda"]["bytes_per_event"], 7) if args.spike_eps else None
    if args.json:
        print(json.dumps({"plan": p, "spike": spike}, indent=1, default=str))
    else:
        print(render(p, spike))
    return 0


if __name__ == "__main__":
    sys.exit(main())
