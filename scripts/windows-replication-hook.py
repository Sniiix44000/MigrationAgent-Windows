#!/usr/bin/python3
"""Invoke the source-side Windows hook over a configured SSH connection."""

import json
import re
import signal
import subprocess
import sys
from pathlib import Path

from importlib.util import module_from_spec, spec_from_file_location

spec = spec_from_file_location("stage_transfer", Path(__file__).with_name("stage-windows-transfer.py"))
stager = module_from_spec(spec)
spec.loader.exec_module(stager)
CONFIG = Path("/etc/migrationcontroller/windows-replication.json")


def interrupt(signum, frame):
    raise InterruptedError("hook interrupted")


def main():
    signal.signal(signal.SIGTERM, interrupt)
    try:
        data = sys.stdin.buffer.read(65537)
        if len(data) > 65536:
            raise ValueError("operation exceeds size limit")
        operation = json.loads(data)
        phase = (operation["kind"], operation["phase"])
        if phase not in {
            ("precopy", "capture"), ("precopy", "transfer"),
            ("cutover", "capture_final"), ("cutover", "transfer_final"),
        } or operation.get("credentials") is not None:
            raise ValueError("unsupported operation")
        configuration = json.loads(CONFIG.read_text(encoding="utf-8"))
        selection = configuration["targets"][operation["migration"]["target"]]
        if selection["source"] != operation["migration"]["source"]:
            raise ValueError("source and target mapping refused")
        host = selection["sshHost"]
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,159}", host):
            raise ValueError("invalid SSH host alias")
        try:
            response = subprocess.run(
                ["/usr/bin/ssh", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
                 "-o", "ConnectTimeout=10", host, "migration-capture"],
                input=data, capture_output=True, check=True, timeout=6900,
            )
        except subprocess.CalledProcessError as failure:
            code = "source_connection"
            if failure.returncode != 255:
                code = "source_transfer" if phase[1] in ("transfer", "transfer_final") else "source_capture"
            print(json.dumps({"errorCode": code}))
            return 1
        if len(response.stdout) > 4096:
            raise ValueError("source response exceeds size limit")
        receipt = json.loads(response.stdout)
        if phase[1] in ("transfer", "transfer_final"):
            try:
                result = stager.stage(Path(selection["receiver"]), Path(selection["staging"]), operation, receipt)
            except (OSError, ValueError, TypeError, KeyError):
                print(json.dumps({"errorCode": "transfer_staging"}))
                return 1
        else:
            result = {key: receipt[key] for key in ("bytesRead", "bytesChanged", "partitionTailBytes")}
            if any(type(value) is not int or value < 0 for value in result.values()):
                raise ValueError("invalid capture metrics")
        print(json.dumps(result))
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
        print("Windows replication hook refused or failed the phase.", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
