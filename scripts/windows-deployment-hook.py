#!/usr/bin/python3
"""Stage the approved Windows installer and invoke the site's fixed launcher."""

import hashlib
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
from pathlib import Path


CONFIG = Path("/etc/migrationcontroller/windows-deployment.json")
PACKAGE = "MigrationAgent-Setup.exe"
PHASES = {"check_agent_access", "copy_installer", "install_agent"}


class Failure(Exception):
    pass


def interrupt(_signal, _frame):
    raise InterruptedError


def verify_package(package, expected):
    with package.open("rb") as stream:
        actual = hashlib.file_digest(stream, "sha256").hexdigest()
    if actual != expected:
        raise Failure("installer_integrity")


def smb(host, credentials, arguments, directory=None, failure="deployment_smb", remote=None):
    username, password = credentials["username"], credentials["password"]
    if any(char in username + password for char in "\r\n\0"):
        raise Failure(failure)
    domain, separator, user = username.rpartition("\\")
    if not separator:
        user, domain = username, ""
    fd = os.memfd_create("migration-smb", os.MFD_CLOEXEC)
    with os.fdopen(fd, "w+b") as auth:
        auth.write(f"username = {user}\npassword = {password}\ndomain = {domain}\n".encode())
        auth.flush()
        auth.seek(0)
        command = ["/usr/bin/smbclient", f"//{host}/ADMIN$", "-A", f"/proc/self/fd/{fd}",
                   "--option=client min protocol=SMB2"]
        if remote:
            command += ["-D", remote]
        result = subprocess.run(
            command + ["-c", arguments],
            cwd=directory, pass_fds=(fd,), stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            stdin=subprocess.DEVNULL, timeout=120, check=False,
        )
    if result.returncode:
        raise Failure(failure)


def cleanup(host, credentials, target):
    # A file may already be absent after successful execution or a partial copy.
    for child in (PACKAGE, "enrollment.json"):
        try:
            smb(host, credentials, f"del {child}", failure="deployment_copy", remote=target)
        except Failure:
            pass
    smb(host, credentials, f"rmdir {target}", failure="deployment_copy")


def deploy(operation, configuration):
    phase, job = operation["phase"], operation["jobId"]
    if operation["kind"] != "deploy" or phase not in PHASES or not re.fullmatch("[A-Z2-7]{26}", job):
        raise Failure("deployment_source")
    source = configuration["sources"].get(operation["migration"]["source"])
    if not source:
        raise Failure("deployment_source")
    host = source["host"]
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9.-]{0,252}", host):
        raise Failure("deployment_source")
    launcher = source.get("launcher")
    if not launcher or not Path(launcher).is_absolute() or not os.access(launcher, os.X_OK):
        raise Failure("deployment_launcher")
    package = Path(configuration["package"])
    checksum = configuration["sha256"].lower()
    if not package.is_absolute() or not re.fullmatch("[0-9a-f]{64}", checksum):
        raise Failure("installer_integrity")
    credentials = operation["credentials"]
    target = f"MigrationAgent-{job}"
    if phase == "check_agent_access":
        verify_package(package, checksum)
        smb(host, credentials, "ls")
        return

    if phase == "copy_installer":
        with tempfile.TemporaryDirectory(prefix="migration-exe-") as temporary:
            # Bind the hash to the exact bytes passed to smbclient.
            staged = Path(temporary) / PACKAGE
            with package.open("rb") as source_file, staged.open("wb") as output:
                while data := source_file.read(1024 * 1024):
                    output.write(data)
            verify_package(staged, checksum)
            smb(host, credentials, f"mkdir {target}", failure="deployment_copy")
            try:
                smb(host, credentials, f"put {PACKAGE}", temporary, "deployment_copy", remote=target)
            except (Failure, OSError, subprocess.SubprocessError, InterruptedError):
                cleanup(host, credentials, target)
                raise
        return

    try:
        enrollment = operation["enrollment"]
        with tempfile.TemporaryDirectory(prefix="migration-enroll-", dir="/dev/shm") as temporary:
            config = Path(temporary) / "enrollment.json"
            with config.open("w", encoding="utf-8", opener=private_file) as stream:
                json.dump(enrollment, stream)
            try:
                smb(host, credentials, "put enrollment.json", temporary, "deployment_copy", remote=target)
            finally:
                config.unlink(missing_ok=True)
        result = subprocess.run(
            [launcher], input=json.dumps({"host": host, "jobId": job, "sha256": checksum}).encode(),
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=300, check=False,
        )
        if result.returncode:
            raise Failure({32: "deployment_policy", 33: "installer_integrity", 78: "deployment_launcher"}.get(
                result.returncode, "deployment_install"))
    finally:
        active_error = sys.exc_info()[0]
        try:
            cleanup(host, credentials, target)
        except (Failure, OSError, subprocess.SubprocessError):
            if active_error is None:
                raise


def private_file(path, flags):
    return os.open(path, flags, 0o600)


def main():
    signal.signal(signal.SIGTERM, interrupt)
    try:
        data = sys.stdin.buffer.read(65537)
        if len(data) > 65536:
            raise Failure("deployment_source")
        deploy(json.loads(data), json.loads(CONFIG.read_text(encoding="utf-8")))
    except Failure as failure:
        print(json.dumps({"errorCode": str(failure)}))
        return 1
    except (OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.SubprocessError):
        print(json.dumps({"errorCode": "deployment_install"}))
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
