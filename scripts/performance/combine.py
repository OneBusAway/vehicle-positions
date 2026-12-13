
#!/usr/bin/env python3
"""Combine independent vehicle-positions benchmark summaries."""

from __future__ import annotations

import argparse
import csv
import json
from datetime import datetime, timezone
from pathlib import Path
from typing import Any


def nested(data: dict[str, Any], *keys: str) -> Any:
    value: Any = data
    for key in keys:
        if not isinstance(value, dict):
            return None
        value = value.get(key)
    return value


def display(value: Any, suffix: str = "") -> str:
    return "n/a" if value is None else f"{value}{suffix}"


def load_summaries(root: Path) -> list[dict[str, Any]]:
    summaries = []

    for path in root.rglob("summary.json"):
        try:
            summary = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as exc:
            print(f"Skipping invalid summary {path}: {exc}")
            continue

        scenario = summary.get("scenario", {})
        if "vehicles" not in scenario:
            print(f"Skipping summary without scenario metadata: {path}")
            continue

        summaries.append(summary)

    return sorted(
        summaries,
        key=lambda item: item["scenario"]["vehicles"],
    )


def make_row(summary: dict[str, Any]) -> dict[str, Any]:
    scenario = summary.get("scenario", {})
    http = summary.get("http", {})
    latency = http.get("latency_ms", {})
    resources = summary.get("resources", {})
    feed = summary.get("gtfs_rt_feed", {})
    database = summary.get("database", {})

    server = resources.get("server", {})
    postgres = resources.get("postgres", {})

    return {
        "vehicles": scenario.get("vehicles"),
        "interval": scenario.get("report_interval"),
        "duration": scenario.get("driving_duration"),
        "successful_reports": http.get("successful_reports"),
        "failed_reports": http.get("failed_reports"),
        "http_p50_ms": latency.get("p50"),
        "http_p95_ms": latency.get("p95"),
        "http_p99_ms": latency.get("p99"),
        "http_max_ms": latency.get("max"),
        "server_cpu_avg_percent": server.get("cpu_percent_average"),
        "server_cpu_peak_percent": server.get("cpu_percent_peak"),
        "server_memory_peak_mib": server.get("memory_mib_peak"),
        "postgres_cpu_avg_percent": postgres.get("cpu_percent_average"),
        "postgres_cpu_peak_percent": postgres.get("cpu_percent_peak"),
        "postgres_memory_peak_mib": postgres.get("memory_mib_peak"),
        "feed_p95_seconds": feed.get("latency_seconds_p95"),
        "database_growth_mib_per_hour": database.get(
            "database_growth_mib_per_hour"
        ),
    }


def write_csv(path: Path, rows: list[dict[str, Any]]) -> None:
    if not rows:
        return

    with path.open("w", newline="", encoding="utf-8") as file:
        writer = csv.DictWriter(file, fieldnames=list(rows[0]))
        writer.writeheader()
        writer.writerows(rows)


def write_markdown(path: Path, rows: list[dict[str, Any]]) -> None:
    columns = [
        ("Vehicles", "vehicles"),
        ("Interval", "interval"),
        ("Duration", "duration"),
        ("Successful", "successful_reports"),
        ("Failed", "failed_reports"),
        ("p50", "http_p50_ms"),
        ("p95", "http_p95_ms"),
        ("p99", "http_p99_ms"),
        ("Max", "http_max_ms"),
        ("Server CPU avg", "server_cpu_avg_percent"),
        ("Server CPU peak", "server_cpu_peak_percent"),
        ("Postgres CPU avg", "postgres_cpu_avg_percent"),
        ("Postgres CPU peak", "postgres_cpu_peak_percent"),
        ("Feed p95 (s)", "feed_p95_seconds"),
        ("DB growth (MiB/h)", "database_growth_mib_per_hour"),
    ]

    lines = [
        "# Combined performance benchmark",
        "",
        f"- Generated: {datetime.now(timezone.utc).isoformat()}",
        f"- Scenarios included: {len(rows)}",
        "- Each scenario ran in its own isolated benchmark environment.",
        "- HTTP latency values are reported independently; percentiles are not averaged across scenarios.",
        "",
        "| " + " | ".join(label for label, _ in columns) + " |",
        "|" + "|".join("---:" for _ in columns) + "|",
    ]

    for row in rows:
        values = []
        for label, key in columns:
            value = row.get(key)
            suffix = " ms" if key in {
                "http_p50_ms", "http_p95_ms", "http_p99_ms", "http_max_ms"
            } else "%" if key.endswith("_percent") else ""
            values.append(display(value, suffix))

        lines.append("| " + " | ".join(values) + " |")

    lines.extend([
        "",
        "## Interpretation",
        "",
        "Each row represents a separate load-test scenario with its own application server and PostgreSQL instance.",
        "These results compare independent scenarios; they do not represent 350 vehicles sharing one server.",
        "",
    ])

    path.write_text("\n".join(lines), encoding="utf-8")


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Combine individual performance benchmark reports."
    )
    parser.add_argument(
        "results_dir",
        type=Path,
        help="Directory containing downloaded benchmark artifacts.",
    )
    args = parser.parse_args()

    if not args.results_dir.is_dir():
        raise SystemExit(f"Results directory does not exist: {args.results_dir}")

    summaries = load_summaries(args.results_dir)

    if not summaries:
        raise SystemExit("No valid summary.json files were found.")

    rows = [make_row(summary) for summary in summaries]

    combined = {
        "schema_version": 1,
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "scenario_count": len(summaries),
        "scenarios": summaries,
    }

    (args.results_dir / "combined-summary.json").write_text(
        json.dumps(combined, indent=2) + "\n",
        encoding="utf-8",
    )

    write_csv(args.results_dir / "combined-summary.csv", rows)
    write_markdown(args.results_dir / "combined-summary.md", rows)

    print(f"Combined {len(rows)} benchmark scenarios.")
    print(args.results_dir / "combined-summary.md")

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
