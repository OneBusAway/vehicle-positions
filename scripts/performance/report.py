#!/usr/bin/env python3
"""Summarize a vehicle-positions load-test run using only the Python stdlib."""

from __future__ import annotations

import argparse
import csv
import json
import math
import re
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path
from typing import Any


def percentile(values: list[float], percent: float) -> float | None:
    if not values:
        return None
    ordered = sorted(values)
    rank = max(1, math.ceil((percent / 100.0) * len(ordered)))
    return ordered[rank - 1]


def number(value: str) -> float | None:
    try:
        return float(value.strip().removesuffix("%"))
    except (TypeError, ValueError):
        return None


def memory_mib(value: str) -> float | None:
    """Parse the current-memory side of docker stats' 'used / limit' value."""
    current = value.split("/", 1)[0].strip()
    match = re.fullmatch(r"([0-9]+(?:\.[0-9]+)?)\s*([A-Za-z]+)", current)
    if not match:
        return None
    amount = float(match.group(1))
    unit = match.group(2)
    factors = {
        "B": 1 / (1024 * 1024),
        "kB": 1000 / (1024 * 1024),
        "KB": 1 / 1024,
        "KiB": 1 / 1024,
        "MB": 1000 * 1000 / (1024 * 1024),
        "MiB": 1,
        "GB": 1000 * 1000 * 1000 / (1024 * 1024),
        "GiB": 1024,
    }
    factor = factors.get(unit)
    return amount * factor if factor is not None else None


def read_cgroup(path: Path) -> dict[str, int]:
    values: dict[str, int] = {}
    if not path.exists():
        return values
    for line in path.read_text(errors="replace").splitlines():
        fields = line.split()
        if len(fields) == 2:
            try:
                values[fields[0]] = int(fields[1])
            except ValueError:
                pass
    return values


def read_db_metrics(path: Path) -> dict[str, int] | None:
    if not path.exists():
        return None
    fields = path.read_text(errors="replace").strip().split("|")
    if len(fields) != 3:
        return None
    try:
        return {
            "database_size_bytes": int(fields[0]),
            "location_points_size_bytes": int(fields[1]),
            "location_points_rows": int(fields[2]),
        }
    except ValueError:
        return None


def read_docker_stats(path: Path) -> dict[str, dict[str, Any]]:
    samples: dict[str, dict[str, list[float]]] = {
        "server": {"cpu_percent": [], "memory_mib": [], "memory_percent": []},
        "postgres": {"cpu_percent": [], "memory_mib": [], "memory_percent": []},
    }
    if not path.exists():
        return {}
    with path.open(newline="") as file:
        for row in csv.reader(file, delimiter="|"):
            if len(row) != 5 or row[0] == "timestamp":
                continue
            _, container, cpu, memory, memory_percent = row
            key = "server" if container.endswith("-server") else "postgres" if container.endswith("-db") else None
            if key is None:
                continue
            cpu_value = number(cpu)
            memory_value = memory_mib(memory)
            memory_percent_value = number(memory_percent)
            if cpu_value is not None:
                samples[key]["cpu_percent"].append(cpu_value)
            if memory_value is not None:
                samples[key]["memory_mib"].append(memory_value)
            if memory_percent_value is not None:
                samples[key]["memory_percent"].append(memory_percent_value)

    result: dict[str, dict[str, Any]] = {}
    for key, metrics in samples.items():
        result[key] = {
            "samples": max((len(values) for values in metrics.values()), default=0),
            "cpu_percent_average": round(sum(metrics["cpu_percent"]) / len(metrics["cpu_percent"]), 3)
            if metrics["cpu_percent"] else None,
            "cpu_percent_peak": round(max(metrics["cpu_percent"]), 3) if metrics["cpu_percent"] else None,
            "memory_mib_peak": round(max(metrics["memory_mib"]), 3) if metrics["memory_mib"] else None,
            "memory_percent_peak": round(max(metrics["memory_percent"]), 3)
            if metrics["memory_percent"] else None,
        }
    return result


def read_feed_stats(path: Path) -> dict[str, Any]:
    latencies: list[float] = []
    payloads: list[int] = []
    status_counts: Counter[str] = Counter()
    failed_samples = 0

    if path.exists():
        with path.open(newline="") as file:
            for row in csv.DictReader(file):
                status = (row.get("http_status") or "").strip()

                try:
                    code = int(status)
                except ValueError:
                    failed_samples += 1
                    continue

                status_counts[status] += 1

                if not 200 <= code < 300:
                    failed_samples += 1
                    continue

                try:
                    latencies.append(float(row["latency_seconds"]))
                    payloads.append(int(row["payload_bytes"]))
                except (KeyError, TypeError, ValueError):
                    continue

    return {
        "samples": len(latencies),
        "failed_samples": failed_samples,
        "status_codes": dict(sorted(status_counts.items())),
        "latency_seconds_p50": percentile(latencies, 50),
        "latency_seconds_p95": percentile(latencies, 95),
        "latency_seconds_max": max(latencies) if latencies else None,
        "payload_bytes_average": round(sum(payloads) / len(payloads), 2)
        if payloads else None,
        "payload_bytes_max": max(payloads) if payloads else None,
    }


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("output_dir", type=Path)
    parser.add_argument("--vehicles", required=True, type=int)
    parser.add_argument("--interval", required=True)
    parser.add_argument("--duration", required=True)
    parser.add_argument("--commit", default="local")
    args = parser.parse_args()

    output = args.output_dir
    log_text = (output / "simulator.log").read_text(errors="replace") if (output / "simulator.log").exists() else ""
    response_lines = re.findall(r"\bPOST\s+(\d{3})\s+\((\d+)ms\)", log_text)
    status_counts = Counter(status for status, _ in response_lines)
    latencies = [float(ms) for _, ms in response_lines]
    transport_failures = len(re.findall(r"\bPOST failed:", log_text))
    other_request_failures = len(re.findall(r"\b(?:request error|marshal error):", log_text))
    success_count = status_counts.get("201", 0)
    failed_count = len(response_lines) - success_count + transport_failures + other_request_failures

    duration_match = re.fullmatch(r"(\d+)([smh])", args.duration)
    if not duration_match:
        raise SystemExit(f"Unsupported duration: {args.duration}")
    duration_value, duration_unit = int(duration_match.group(1)), duration_match.group(2)
    duration_minutes = duration_value / 60 if duration_unit == "s" else duration_value if duration_unit == "m" else duration_value * 60

    db_start = read_db_metrics(output / "database-start.psv")
    db_end = read_db_metrics(output / "database-end.psv")
    database: dict[str, Any] = {"start": db_start, "end": db_end}
    if db_start and db_end:
        database["database_growth_bytes"] = db_end["database_size_bytes"] - db_start["database_size_bytes"]
        database["location_points_growth_bytes"] = db_end["location_points_size_bytes"] - db_start["location_points_size_bytes"]
        database["location_points_rows_added"] = db_end["location_points_rows"] - db_start["location_points_rows"]
        database["database_growth_mib_per_hour"] = round(
            database["database_growth_bytes"] / (1024 * 1024) * 60 / duration_minutes, 3
        ) if duration_minutes > 0 else None

    server_start = read_cgroup(output / "server-cpu-start.txt")
    server_end = read_cgroup(output / "server-cpu-end.txt")
    postgres_start = read_cgroup(output / "postgres-cpu-start.txt")
    postgres_end = read_cgroup(output / "postgres-cpu-end.txt")

    def throttle_delta(start: dict[str, int], end: dict[str, int]) -> int | None:
        if "throttled_usec" not in start or "throttled_usec" not in end:
            return None
        return max(0, end["throttled_usec"] - start["throttled_usec"])

    resources = read_docker_stats(output / "docker-stats.psv")
    if "server" in resources:
        resources["server"]["cpu_throttled_usec"] = throttle_delta(server_start, server_end)
    if "postgres" in resources:
        resources["postgres"]["cpu_throttled_usec"] = throttle_delta(postgres_start, postgres_end)

    summary = {
        "schema_version": 1,
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "commit": args.commit,
        "scenario": {
            "vehicles": args.vehicles,
            "report_interval": args.interval,
            "driving_duration": args.duration,
            "resource_limits": {
                "server": {"cpus": 1, "memory": "1g"},
                "postgres": {"cpus": 1, "memory": "1g"},
            },
        },
        "http": {
            "successful_reports": success_count,
            "failed_reports": failed_count,
            "status_codes": dict(sorted(status_counts.items())),
            "latency_ms": {
                "samples": len(latencies),
                "p50": percentile(latencies, 50),
                "p95": percentile(latencies, 95),
                "p99": percentile(latencies, 99),
                "max": max(latencies) if latencies else None,
            },
        },
        "resources": resources,
        "gtfs_rt_feed": read_feed_stats(output / "feed-stats.csv"),
        "database": database,
        "simulator_exit_code": int((output / "simulator-exit-code.txt").read_text().strip())
        if (output / "simulator-exit-code.txt").exists() else None,
    }

    (output / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")

    csv_row = {
        "commit": args.commit,
        "vehicles": args.vehicles,
        "report_interval": args.interval,
        "driving_duration": args.duration,
        "successful_reports": success_count,
        "failed_reports": failed_count,
        "http_p50_ms": summary["http"]["latency_ms"]["p50"],
        "http_p95_ms": summary["http"]["latency_ms"]["p95"],
        "http_p99_ms": summary["http"]["latency_ms"]["p99"],
        "http_max_ms": summary["http"]["latency_ms"]["max"],
        "server_cpu_average_percent": resources.get("server", {}).get("cpu_percent_average"),
        "server_cpu_peak_percent": resources.get("server", {}).get("cpu_percent_peak"),
        "server_memory_peak_mib": resources.get("server", {}).get("memory_mib_peak"),
        "postgres_cpu_average_percent": resources.get("postgres", {}).get("cpu_percent_average"),
        "postgres_cpu_peak_percent": resources.get("postgres", {}).get("cpu_percent_peak"),
        "postgres_memory_peak_mib": resources.get("postgres", {}).get("memory_mib_peak"),
        "feed_p95_seconds": summary["gtfs_rt_feed"]["latency_seconds_p95"],
        "feed_payload_max_bytes": summary["gtfs_rt_feed"]["payload_bytes_max"],
        "database_growth_mib_per_hour": database.get("database_growth_mib_per_hour"),
        "location_points_rows_added": database.get("location_points_rows_added"),
    }
    with (output / "summary.csv").open("w", newline="") as file:
        writer = csv.DictWriter(file, fieldnames=list(csv_row))
        writer.writeheader()
        writer.writerow(csv_row)

    def display(value: Any, suffix: str = "") -> str:
        return "n/a" if value is None else f"{value}{suffix}"

    lines = [
        f"## Performance benchmark: {args.vehicles} vehicles",
        "",
        f"- Commit: `{args.commit}`",
        f"- Reporting interval: `{args.interval}`",
        f"- Driving duration: `{args.duration}` (driver provisioning is excluded)",
        "- Application server and PostgreSQL limits: 1 CPU, 1 GiB memory each",
        "",
        "### HTTP position reports",
        "",
        "| Metric | Result |",
        "|---|---:|",
        f"| Successful reports (201) | {success_count} |",
        f"| Failed reports | {failed_count} |",
        f"| HTTP p50 | {display(summary['http']['latency_ms']['p50'], ' ms')} |",
        f"| HTTP p95 | {display(summary['http']['latency_ms']['p95'], ' ms')} |",
        f"| HTTP p99 | {display(summary['http']['latency_ms']['p99'], ' ms')} |",
        f"| HTTP maximum | {display(summary['http']['latency_ms']['max'], ' ms')} |",
        "",
        "### Resource utilization",
        "",
        "| Container | Average CPU | Peak CPU | Peak memory | CPU throttled |",
        "|---|---:|---:|---:|---:|",
    ]
    for key, label in (("server", "Application server"), ("postgres", "PostgreSQL")):
        item = resources.get(key, {})
        throttled = item.get("cpu_throttled_usec")
        lines.append(
            f"| {label} | {display(item.get('cpu_percent_average'), '%')} | "
            f"{display(item.get('cpu_percent_peak'), '%')} | "
            f"{display(item.get('memory_mib_peak'), ' MiB')} | "
            f"{display(round(throttled / 1_000_000, 3) if throttled is not None else None, ' s')} |"
        )
    lines.extend([
        "",
        "### GTFS-Realtime feed",
        "",
        f"- Samples: {summary['gtfs_rt_feed']['samples']}",
        f"- Fetch p50 / p95: {display(summary['gtfs_rt_feed']['latency_seconds_p50'], ' s')} / {display(summary['gtfs_rt_feed']['latency_seconds_p95'], ' s')}",
        f"- Maximum payload: {display(summary['gtfs_rt_feed']['payload_bytes_max'], ' bytes')}",
        "",
        "### Database growth",
        "",
        f"- Estimated database growth: {display(database.get('database_growth_mib_per_hour'), ' MiB/hour')}",
        f"- `location_points` rows added during driving: {display(database.get('location_points_rows_added'))}",
        "",
        "Raw simulator logs, Docker samples, cgroup counters, database measurements, JSON and CSV summaries are available in the workflow artifact.",
        "",
        "> GitHub-hosted runner measurements are comparative CI observations, not production capacity guarantees. Runner hardware and co-tenancy can affect results.",
        "",
    ])
    markdown = "\n".join(lines)
    (output / "summary.md").write_text(markdown)
    print(markdown)

    return 1 if failed_count > 0 or success_count == 0 else 0


if __name__ == "__main__":
    raise SystemExit(main())
