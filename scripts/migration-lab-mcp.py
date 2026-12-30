#!/usr/bin/env python3
"""Read-only stdio MCP adapter for the migration lab (Python SDK v1)."""

import argparse
import json
from pathlib import Path
import re
import shlex
import subprocess
import sys
from typing import Annotated

from mcp.server.fastmcp import FastMCP
from mcp.server.fastmcp.exceptions import ToolError
from mcp.types import CallToolResult, TextContent, ToolAnnotations
from pydantic import Field

HOOK = Path(__file__).with_name("lvm-thin-hook.py").resolve()
Identifier = Annotated[str, Field(pattern=r"^[A-Za-z0-9_-]{1,60}$")]
VMID = Annotated[int, Field(strict=True, ge=100, le=999999999)]
READ_ONLY = ToolAnnotations(readOnlyHint=True, destructiveHint=False)


def run_summary(command, *, input_bytes=None):
    try:
        result = subprocess.run(command, input=input_bytes, stdin=None if input_bytes is not None else subprocess.DEVNULL,
                                check=True, capture_output=True, timeout=90)
        data = json.loads(result.stdout)
        if not isinstance(data, dict):
            raise ValueError("expected a JSON object")
    except subprocess.TimeoutExpired as error:
        raise ToolError("Le banc n’a pas répondu dans le délai imparti.") from error
    except subprocess.CalledProcessError as error:
        message = ("Accès SSH au banc indisponible." if error.returncode == 255 else
                   "Le résumé est indisponible. Vérifier le job, l’export ou le stockage demandé.")
        raise ToolError(message) from error
    except (OSError, ValueError) as error:
        raise ToolError("Impossible de lire le résumé JSON du banc.") from error
    return CallToolResult(
        content=[TextContent(type="text", text=json.dumps(data, ensure_ascii=False, separators=(",", ":")))],
        structuredContent=data,
    )


def dashboard_for_job(dashboards, job_id):
    for path in dashboards:
        try:
            data = path.read_bytes()
            jobs = json.loads(data)["jobs"]
            if any(job["id"] == job_id for job in jobs or []):
                return path, data
        except (OSError, ValueError, KeyError, TypeError) as error:
            raise ToolError(f"Export du contrôleur indisponible ou invalide : {path.name}.") from error
    raise ToolError("Job absent des exports configurés du contrôleur.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dashboard", type=Path, action="append", required=True)
    parser.add_argument("--proof", action="append", default=[], help="preuve du premier export")
    parser.add_argument("--dashboard-proof", nargs=2, action="append", default=[],
                        metavar=("EXPORT", "PREUVE"))
    parser.add_argument("--ssh-host", help="destination SSH du banc ; omettre sur le nœud Proxmox")
    parser.add_argument("--ssh-control", type=Path, help="socket SSH de multiplexage")
    parser.add_argument("--node", default="pve01")
    args = parser.parse_args()
    if args.ssh_host and not re.fullmatch(r"[a-zA-Z0-9_.-]+(?:@[a-zA-Z0-9_.-]+)?", args.ssh_host):
        parser.error("destination SSH invalide")
    dashboards = dict.fromkeys(path.resolve() for path in args.dashboard)
    proofs = {path: [] for path in dashboards}
    proofs[next(iter(dashboards))].extend(args.proof)
    for dashboard, proof in args.dashboard_proof:
        path = Path(dashboard).resolve()
        if path not in proofs:
            parser.error("--dashboard-proof exige un export déclaré par --dashboard")
        proofs[path].append(proof)

    mcp = FastMCP("migration-lab")

    @mcp.tool(annotations=READ_ONLY)
    def migration_status(job_id: Identifier) -> CallToolResult:
        """Résume un job parmi les exports configurés du contrôleur."""
        dashboard, data = dashboard_for_job(dashboards, job_id)
        command = [sys.executable, str(HOOK), "migration-status", "-", job_id]
        for proof in proofs[dashboard]:
            command.extend(("--proof", proof))
        return run_summary(command, input_bytes=data)

    @mcp.tool(annotations=READ_ONLY)
    def lab_inventory(
        storage: Annotated[str, Field(pattern=r"^F-SSD02$")] = "F-SSD02",
        vmids: Annotated[list[VMID], Field(max_length=16)] | None = None,
        snapshots: Annotated[list[Identifier], Field(max_length=16)] | None = None,
    ) -> CallToolResult:
        """Relève l’espace libre, les VM demandées et les instantanés LVM de F-SSD02."""
        query = ["lab-inventory", "--node", args.node, "--storage", storage]
        for vmid in dict.fromkeys(vmids or []):
            query.extend(("--vm", str(vmid)))
        for snapshot in dict.fromkeys(snapshots or []):
            query.extend(("--snapshot", snapshot))
        if not args.ssh_host:
            return run_summary([sys.executable, str(HOOK), *query])
        ssh = ["ssh", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
               "-o", "ConnectTimeout=5", "-o", "ClearAllForwardings=yes"]
        if args.ssh_control:
            ssh.extend(("-S", str(args.ssh_control)))
        remote = shlex.join(["/usr/bin/python3", "-", *query])
        return run_summary([*ssh, "--", args.ssh_host, remote], input_bytes=HOOK.read_bytes())

    mcp.run(transport="stdio")


if __name__ == "__main__":
    main()
