# Resilience to memory pressure (slow down but keep going)

On the test server (`192.0.2.10`), when RAM/swap filled up, SSH and the network dropped and long queries hung.
The changes below prevent this. All of them can be re-applied (idempotent).

| Layer | Setting | Effect |
|---|---|---|
| ClickHouse server | `pipeline/clickhouse/memory.xml`: RAM ratio 0.95 -> 0.60 | 40% of the machine is left to the operating system and other services; if exceeded, the QUERY fails and the server does not crash |
| ClickHouse query | `pipeline/clickhouse/users.xml`: `max_bytes_before_external_group_by/sort` = 1 GiB, `max_memory_usage` = 6 GiB, 12 GiB per user | Heavy aggregation/sorting spills to disk instead of memory (it slows down, it does not stop). Verification: a GROUP BY needing ~7 GiB finished in 8.4 s with a 1.17 GiB peak |
| Containers | `persist_limits.sh` (+ `qubesight-limits.service`): ClickHouse 16g, worker 6g, MySQL 4g ... | The cgroup slows things down as the ceiling is approached; one container cannot choke the whole machine. Re-applied at boot |
| Worker (Go) | `GOMEMLIMIT=4GiB`, `GOGC=400` | As the memory ceiling is approached GC becomes more frequent (it slows down), it does not go to OOM |
| Kernel | `vm.min_free_kbytes=524288`, swap 2 -> 10 GiB | The network stack and SSH do not wait for allocation |
| OOM protection | `sshd` -1000, `tailscaled` -900 | When memory is scarce, access is the last victim |

Apply with: `bash harden_host.sh` and `bash persist_limits.sh` (root).
